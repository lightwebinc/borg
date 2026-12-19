package borgrec

import (
	"bytes"
	"encoding/binary"
	"fmt"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	sighash "github.com/bsv-blockchain/go-sdk/transaction/sighash"
)

// SigHashType is the one sighash byte a token input's signature counts
// with, SIGHASH_ALL|FORKID: any other would not sign the outputs.
const SigHashType byte = 0x41

// Output positions of a token transaction. The token output is the first;
// a root token's anchor the second; its recovery anchor, when its record
// names a recovery key, the third. Change follows.
const (
	VoutToken    = 0
	VoutAnchor   = 1
	VoutRecovery = 2
)

// Outpoint is an outpoint as an origin writes it: the txid in hash byte
// order, then the index as four bytes little endian, which are the 36 bytes
// an input serializes its outpoint as.
func Outpoint(txid [32]byte, vout uint32) [OriginLen]byte {
	var o [OriginLen]byte
	copy(o[:32], txid[:])
	binary.LittleEndian.PutUint32(o[32:], vout)
	return o
}

func inputOutpoint(in *transaction.TransactionInput) [OriginLen]byte {
	var t [32]byte
	if in.SourceTXID != nil {
		copy(t[:], in.SourceTXID[:])
	}
	return Outpoint(t, in.SourceTxOutIndex)
}

// Txid is the transaction's id in hash byte order.
func Txid(tx *transaction.Transaction) [32]byte {
	var t [32]byte
	copy(t[:], tx.TxID()[:])
	return t
}

// ReadToken reads the token output of a token transaction: its first
// output, 1 satoshi, held to the script its record gives.
func ReadToken(tx *transaction.Transaction) (*TokenOutput, error) {
	if tx == nil || len(tx.Outputs) == 0 || tx.Outputs[VoutToken].LockingScript == nil || tx.Outputs[VoutToken].Satoshis != 1 {
		return nil, fmt.Errorf("%w: the first output is not a 1 satoshi token output", ErrShape)
	}
	return ReadTokenScript(*tx.Outputs[VoutToken].LockingScript)
}

// spends reports whether input vin of tx spends output vout of parent.
func spends(tx *transaction.Transaction, vin int, parent *transaction.Transaction, vout uint32) bool {
	if vin >= len(tx.Inputs) || int(vout) >= len(parent.Outputs) {
		return false
	}
	return inputOutpoint(tx.Inputs[vin]) == Outpoint(Txid(parent), vout)
}

// VerifyInput checks that input vin of tx, which spends an output with the
// locking script prev and prevSats satoshis, carries a valid signature of
// each of keys with sighash byte 0x41. The unlocking script is not held to
// one form: the pushes are read wherever they are and every other push is
// ignored, so a copy of the token with its unlock encoded another way, or
// with pushes added, passes exactly when the original does.
func VerifyInput(tx *transaction.Transaction, vin int, prev []byte, prevSats uint64, keys []*ec.PublicKey) error {
	if vin >= len(tx.Inputs) || tx.Inputs[vin].UnlockingScript == nil {
		return ErrUnlock
	}
	chunks, err := script.DecodeScript(*tx.Inputs[vin].UnlockingScript)
	if err != nil {
		return ErrUnlock
	}
	ls := script.Script(prev)
	tx.Inputs[vin].SetSourceTxOutput(&transaction.TransactionOutput{Satoshis: prevSats, LockingScript: &ls})
	digest, err := tx.CalcInputSignatureHash(uint32(vin), sighash.Flag(SigHashType))
	if err != nil {
		return ErrUnlock
	}
	// Every push that parses as a signature with sighash byte 0x41 is a
	// candidate, and each key needs one that verifies under it. Every other
	// push is ignored, whatever it looks like: the lock does not read it,
	// so it cannot make a mined spend any less the spend of the keys that
	// signed.
	var sigs []*ec.Signature
	for _, c := range chunks {
		d := c.Data
		if len(d) < 9 || d[len(d)-1] != SigHashType {
			continue
		}
		if sig, err := ec.ParseDERSignature(d[:len(d)-1]); err == nil {
			sigs = append(sigs, sig)
		}
	}
	for _, k := range keys {
		found := false
		for _, s := range sigs {
			if s.Verify(digest, k) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%w: no signature of a key by names", ErrUnlock)
		}
	}
	return nil
}

// createsAnchor reports an anchor or a recovery anchor among the outputs.
func createsAnchor(tx *transaction.Transaction) bool {
	for _, o := range tx.Outputs {
		if o.LockingScript == nil {
			continue
		}
		if k := Classify(*o.LockingScript); k == KindAnchor || k == KindRecovery {
			return true
		}
	}
	return false
}

// CheckStepTx is the whole of a well-formed step, from the step and its
// parent: the step's first input spends the parent's token output with the
// signatures of the quorum `by` names; its record follows the parent's
// (CheckStep); its field signature is the first named signer's; and it
// creates no anchor and no recovery anchor. Whether the parent is mined is
// the caller's check.
func CheckStepTx(parentTx, stepTx *transaction.Transaction) (*TokenOutput, error) {
	parent, err := ReadToken(parentTx)
	if err != nil {
		return nil, err
	}
	step, err := ReadToken(stepTx)
	if err != nil {
		return nil, err
	}
	if !spends(stepTx, 0, parentTx, VoutToken) {
		return nil, fmt.Errorf("%w: the first input does not spend the parent's token output", ErrShape)
	}
	if err := CheckStep(parent.Org, Txid(parentTx), step.Org); err != nil {
		return nil, err
	}
	if err := VerifyFieldSig(parent.Org, step); err != nil {
		return nil, err
	}
	keys, err := InputKeys(parent.Org, step.Org)
	if err != nil {
		return nil, err
	}
	if err := VerifyInput(stepTx, 0, *parentTx.Outputs[VoutToken].LockingScript, 1, keys); err != nil {
		return nil, err
	}
	if createsAnchor(stepTx) {
		return nil, fmt.Errorf("%w: a step creates no anchor", ErrShape)
	}
	return step, nil
}

// checkRootOutputs holds a root token's outputs to its record: exactly one
// anchor, the second output, under its org; and exactly one recovery
// anchor, the third, when its record names a recovery key, else none.
func checkRootOutputs(tx *transaction.Transaction, o *Org) error {
	anchors, recoveries := 0, 0
	for _, out := range tx.Outputs {
		if out.LockingScript == nil {
			continue
		}
		switch Classify(*out.LockingScript) {
		case KindAnchor:
			anchors++
		case KindRecovery:
			recoveries++
		}
	}
	want, err := AnchorScript(o.Org)
	if err != nil {
		return err
	}
	at := func(vout int, script []byte) bool {
		return len(tx.Outputs) > vout && tx.Outputs[vout].LockingScript != nil && tx.Outputs[vout].Satoshis == 1 &&
			bytes.Equal(*tx.Outputs[vout].LockingScript, script)
	}
	if anchors != 1 || !at(VoutAnchor, want) {
		return fmt.Errorf("%w: a root token's second output is its one anchor", ErrLock)
	}
	if len(o.Recovery) == 0 {
		if recoveries != 0 {
			return fmt.Errorf("%w: a recovery anchor without a recovery key", ErrLock)
		}
		return nil
	}
	if want, err = RecoveryScript(o.Recovery); err != nil {
		return err
	}
	if recoveries != 1 || !at(VoutRecovery, want) {
		return fmt.Errorf("%w: a root token's third output is its one recovery anchor", ErrLock)
	}
	return nil
}

// CheckFirstTx is the seq 0 token from its own bytes: a root token whose
// origin is the outpoint its first input spends, with its anchor (and
// recovery anchor), signed in its field by its own root key. That the
// outpoint is an output of the root's chain tree, and mined, needs the tree
// (CheckChainFunding).
func CheckFirstTx(tx *transaction.Transaction) (*TokenOutput, error) {
	t, err := ReadToken(tx)
	if err != nil {
		return nil, err
	}
	if t.Org.Seq != 0 {
		return nil, fmt.Errorf("%w: not a first token", ErrChain)
	}
	if len(tx.Inputs) == 0 || inputOutpoint(tx.Inputs[0]) != t.Org.Origin {
		return nil, fmt.Errorf("%w: origin is the outpoint the first input spends", ErrChain)
	}
	if err := VerifyFieldSig(nil, t); err != nil {
		return nil, err
	}
	return t, checkRootOutputs(tx, t.Org)
}

// CheckChainFunding holds the output a first token spends to the chain
// tree's form: `<derive(org, "chain")> OP_CHECKSIG <62 6f 02> OP_DROP`.
func CheckChainFunding(first *TokenOutput, funding []byte) error {
	want, err := ChainFundingScript(first.Org.Org)
	if err != nil {
		return err
	}
	if !bytes.Equal(want, funding) {
		return fmt.Errorf("%w: the first token does not spend its root's chain tree", ErrLock)
	}
	return nil
}

// CheckRootTx is a root token of the root's own (`by` [0]) from its bytes,
// its parent's transaction and the transaction of the anchor it spends.
// A root step spends the parent's token output (first input) and an anchor
// (second input); a resume spends the anchor of its parent, which is
// therefore a root token, and nothing else of the chain (first input). resume
// reports which it is. The inputs are signed by the parent's root key (the
// old key in a handover); the field by the token's own.
//
// Whether the anchor spent is the chain's current one, and whether the
// parent is the tip or the latest root token, are reader and index rules.
func CheckRootTx(parentTx, anchorTx, tx *transaction.Transaction) (tok *TokenOutput, resume bool, err error) {
	parent, err := ReadToken(parentTx)
	if err != nil {
		return nil, false, err
	}
	anchored, err := ReadToken(anchorTx)
	if err != nil {
		return nil, false, err
	}
	if tok, err = ReadToken(tx); err != nil {
		return nil, false, err
	}
	if err = CheckRoot(parent.Org, Txid(parentTx), tok.Org); err != nil {
		return nil, false, err
	}
	if err = CheckAnchor(anchored.Org, parent.Org); err != nil {
		return nil, false, err
	}
	if err = VerifyFieldSig(parent.Org, tok); err != nil {
		return nil, false, err
	}
	anchorIn := 1
	if !spends(tx, 0, parentTx, VoutToken) {
		anchorIn, resume = 0, true
	}
	if !spends(tx, anchorIn, anchorTx, VoutAnchor) {
		return nil, false, fmt.Errorf("%w: a root token spends an anchor", ErrShape)
	}
	if resume && Txid(anchorTx) != Txid(parentTx) {
		return nil, false, fmt.Errorf("%w: a resume spends the anchor of its parent, the latest root token", ErrStep)
	}
	anchorKey, err := derive(AnchorDerivation, parent.Org.Org)
	if err != nil {
		return nil, false, err
	}
	if err = VerifyInput(tx, anchorIn, *anchorTx.Outputs[VoutAnchor].LockingScript, 1, []*ec.PublicKey{anchorKey}); err != nil {
		return nil, false, err
	}
	if !resume {
		keys, kerr := InputKeys(parent.Org, tok.Org)
		if kerr != nil {
			return nil, false, kerr
		}
		if err = VerifyInput(tx, 0, *parentTx.Outputs[VoutToken].LockingScript, 1, keys); err != nil {
			return nil, false, err
		}
	}
	return tok, resume, checkRootOutputs(tx, tok.Org)
}

// CheckRecoveryTx is a recovery token from its bytes and the transaction of
// the root token p whose recovery anchor it spends (first input): signed on
// the input and in the field by p's recovery key.
func CheckRecoveryTx(pTx, tx *transaction.Transaction) (*TokenOutput, error) {
	p, err := ReadToken(pTx)
	if err != nil {
		return nil, err
	}
	tok, err := ReadToken(tx)
	if err != nil {
		return nil, err
	}
	if err := CheckRecoveryToken(p.Org, Txid(pTx), tok.Org); err != nil {
		return nil, err
	}
	if !spends(tx, 0, pTx, VoutRecovery) {
		return nil, fmt.Errorf("%w: a recovery token's first input spends the recovery anchor", ErrShape)
	}
	if err := VerifyFieldSig(p.Org, tok); err != nil {
		return nil, err
	}
	key, err := derive(RecoverDerivation, p.Org.Recovery)
	if err != nil {
		return nil, err
	}
	if err := VerifyInput(tx, 0, *pTx.Outputs[VoutRecovery].LockingScript, 1, []*ec.PublicKey{key}); err != nil {
		return nil, err
	}
	return tok, checkRootOutputs(tx, tok.Org)
}
