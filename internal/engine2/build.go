package engine2

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	sighash "github.com/bsv-blockchain/go-sdk/transaction/sighash"
	"github.com/lightwebinc/bcommon/mint"

	"github.com/lightwebinc/borg/borgrec"
)

// Funder pays fees: one input the wallet funds a transaction with, and the
// script its change goes back to. A purse or a pool fills it in service;
// each call gives an output not given before.
type Funder interface {
	Fee(ctx context.Context) (mint.Input, *script.Script, error)
}

// Builder builds and signs transactions. It sends nothing.
type Builder struct {
	Fees   mint.Fees
	Funder Funder
}

// ErrNoFunder is a mineable transaction asked of a builder with no Funder.
var ErrNoFunder = errors.New("engine2: no funder for the fee")

// form is an unlocking script's shape from its signatures (sighash byte
// included).
type form func(sigs [][]byte) []byte

func push(b []byte) []byte {
	if len(b) <= 75 {
		return append([]byte{byte(len(b))}, b...)
	}
	return append([]byte{script.OpPUSHDATA1, byte(len(b))}, b...)
}

// one is `<sig>`: a funding output, a chain tree output, an anchor, a
// recovery anchor, the root's branch of a token output with no signers.
func one(sigs [][]byte) []byte { return push(sigs[0]) }

// root is `<sig> OP_1`: the root's branch of a token output with signers.
func root(sigs [][]byte) []byte { return append(push(sigs[0]), script.Op1) }

// signers is `OP_0 <sig> ... <sig> OP_0`: the signers' branch.
func signers(sigs [][]byte) []byte {
	out := []byte{script.Op0}
	for _, s := range sigs {
		out = append(out, push(s)...)
	}
	return append(out, script.Op0)
}

// unlock signs one borg input through the wallets of its keys, all under
// keyID, with sighash 0x41.
type unlock struct {
	ctx   context.Context
	keys  []*Keys
	keyID string
	form  form
}

func (u *unlock) Sign(tx *transaction.Transaction, i uint32) (*script.Script, error) {
	digest, err := tx.CalcInputSignatureHash(i, sighash.Flag(borgrec.SigHashType))
	if err != nil {
		return nil, err
	}
	sigs := make([][]byte, len(u.keys))
	for j, k := range u.keys {
		s, err := k.Sign(u.ctx, u.keyID, digest)
		if err != nil {
			return nil, err
		}
		sigs[j] = append(s, borgrec.SigHashType)
	}
	s := script.Script(u.form(sigs))
	return &s, nil
}

func (u *unlock) EstimateLength(*transaction.Transaction, uint32) uint32 {
	return uint32(len(u.keys))*75 + 4
}

func input(ctx context.Context, tx *transaction.Transaction, vout uint32, keyID string, f form, keys ...*Keys) mint.Input {
	return mint.Input{Tx: tx, Vout: vout, Unlocker: &unlock{ctx: ctx, keys: keys, keyID: keyID, form: f}}
}

// fieldSig signs a token's fields (the tag, then the record).
func fieldSig(ctx context.Context, k *Keys, keyID string, rec []byte) ([]byte, error) {
	d := sha256.Sum256(append(append([]byte(nil), borgrec.TagToken...), rec...))
	return k.Sign(ctx, keyID, d[:])
}

func out(b []byte, err error) (*transaction.TransactionOutput, error) {
	if err != nil {
		return nil, err
	}
	s := script.Script(b)
	return &transaction.TransactionOutput{Satoshis: 1, LockingScript: &s}, nil
}

// tokenOutputs are o's token output and, for a root token, its anchor and
// recovery anchor, the field signed by field under keyID.
func tokenOutputs(ctx context.Context, o *borgrec.Org, field *Keys, keyID string) ([]*transaction.TransactionOutput, error) {
	rec, err := o.Encode()
	if err != nil {
		return nil, err
	}
	sig, err := fieldSig(ctx, field, keyID, rec)
	if err != nil {
		return nil, err
	}
	t, err := out(borgrec.TokenScript(o, rec, sig))
	if err != nil {
		return nil, err
	}
	outs := []*transaction.TransactionOutput{t}
	if o.IsRoot() {
		a, err := out(borgrec.AnchorScript(o.Org))
		if err != nil {
			return nil, err
		}
		outs = append(outs, a)
		if len(o.Recovery) != 0 {
			r, err := out(borgrec.RecoveryScript(o.Recovery))
			if err != nil {
				return nil, err
			}
			outs = append(outs, r)
		}
	}
	return outs, nil
}

// token is the token transaction: the chain's inputs first, then the fee
// input; the token's outputs first, then change.
func (b *Builder) token(ctx context.Context, o *borgrec.Org, field *Keys, keyID string, ins ...mint.Input) (*transaction.Transaction, error) {
	outs, err := tokenOutputs(ctx, o, field, keyID)
	if err != nil {
		return nil, err
	}
	return b.spend(ctx, ins, outs)
}

func (b *Builder) spend(ctx context.Context, ins []mint.Input, outs []*transaction.TransactionOutput) (*transaction.Transaction, error) {
	if b.Funder == nil {
		return nil, ErrNoFunder
	}
	fee, change, err := b.Funder.Fee(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine2: fee input: %w", err)
	}
	return mint.Spend(ins, outs, &fee, change, b.Fees)
}

// ChainTree is root's chain funding tree: n outputs of 1 satoshi, each
// the origin of a chain.
func (b *Builder) ChainTree(ctx context.Context, rootKey *Keys, n int) (*transaction.Transaction, error) {
	lock, err := borgrec.ChainFundingScript(rootKey.Pub())
	if err != nil {
		return nil, err
	}
	return b.tree(ctx, lock, n)
}

// FundingTree is issuer's carrier funding tree: n outputs of 1 satoshi.
func (b *Builder) FundingTree(ctx context.Context, issuer *Keys, n int) (*transaction.Transaction, error) {
	lock, err := borgrec.FundingScript(issuer.Pub())
	if err != nil {
		return nil, err
	}
	return b.tree(ctx, lock, n)
}

func (b *Builder) tree(ctx context.Context, lock []byte, n int) (*transaction.Transaction, error) {
	if b.Funder == nil {
		return nil, ErrNoFunder
	}
	fee, change, err := b.Funder.Fee(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine2: fee input: %w", err)
	}
	s := script.Script(lock)
	return mint.FundingTree(&s, n, 1, fee, change, b.Fees)
}

// First is the seq 0 token of o, spending output vout of root's chain
// tree (o.Origin must name it).
func (b *Builder) First(ctx context.Context, rootKey *Keys, tree *transaction.Transaction, vout uint32, o *borgrec.Org) (*transaction.Transaction, error) {
	if o.Origin != borgrec.Outpoint(borgrec.Txid(tree), vout) {
		return nil, errors.New("engine2: the record's origin is not the tree output spent")
	}
	return b.token(ctx, o, rootKey, borgrec.KeyOrg, input(ctx, tree, vout, borgrec.KeyChain, one, rootKey))
}

// Step is the step o on parentTx, signed by the signers at o.By (keys in
// that order: one per position).
func (b *Builder) Step(ctx context.Context, parentTx *transaction.Transaction, parent, o *borgrec.Org, keys ...*Keys) (*transaction.Transaction, error) {
	if len(keys) != len(o.By) || len(keys) == 0 {
		return nil, errors.New("engine2: one key per signer `by` names")
	}
	for i, p := range o.By {
		if p == 0 || int(p) > len(parent.Signers) || Position(parent.Signers, keys[i].Pub()) != p {
			return nil, fmt.Errorf("engine2: key %d is not the signer at position %d", i, p)
		}
	}
	return b.token(ctx, o, keys[0], borgrec.KeyOrg, input(ctx, parentTx, borgrec.VoutToken, borgrec.KeyOrg, signers, keys...))
}

// RootStep is the root token o on parentTx by the parent's root (signer),
// spending the parent's token output and anchorTx's anchor; field is the
// token's own root (signer, unless o hands the chain over).
func (b *Builder) RootStep(ctx context.Context, signer, field *Keys, parentTx *transaction.Transaction, parent *borgrec.Org, anchorTx *transaction.Transaction, o *borgrec.Org) (*transaction.Transaction, error) {
	f := root
	if len(parent.Signers) == 0 {
		f = one
	}
	return b.token(ctx, o, field, borgrec.KeyOrg,
		input(ctx, parentTx, borgrec.VoutToken, borgrec.KeyOrg, f, signer),
		input(ctx, anchorTx, borgrec.VoutAnchor, borgrec.KeyAnchor, one, signer))
}

// Resume is the resume o by signer: it spends anchorTx's anchor only
// (anchorTx is o's parent, the latest root token).
func (b *Builder) Resume(ctx context.Context, signer, field *Keys, anchorTx *transaction.Transaction, o *borgrec.Org) (*transaction.Transaction, error) {
	return b.token(ctx, o, field, borgrec.KeyOrg, input(ctx, anchorTx, borgrec.VoutAnchor, borgrec.KeyAnchor, one, signer))
}

// Recovery is the recovery token o by the recovery key, on pTx's recovery
// anchor.
func (b *Builder) Recovery(ctx context.Context, recovery *Keys, pTx *transaction.Transaction, o *borgrec.Org) (*transaction.Transaction, error) {
	return b.token(ctx, o, recovery, borgrec.KeyRecover, input(ctx, pTx, borgrec.VoutRecovery, borgrec.KeyRecover, one, recovery))
}

// Carrier is a carrier of rec by issuer on output vout of its funding
// tree. A carrier is never mined (its lock time is far ahead and its
// input not final), so it carries no fee and no change.
func Carrier(ctx context.Context, issuer *Keys, rec []byte, tree *transaction.Transaction, vout uint32) (*transaction.Transaction, error) {
	if int(vout) >= len(tree.Outputs) {
		return nil, errors.New("engine2: funding output out of range")
	}
	d := sha256.Sum256(rec)
	fs, err := issuer.Sign(ctx, borgrec.KeyCarrier, d[:])
	if err != nil {
		return nil, err
	}
	lock, err := borgrec.CarrierScript(issuer.Pub(), rec, fs)
	if err != nil {
		return nil, err
	}
	src := tree.Outputs[vout]
	ls := script.Script(lock)
	tx := transaction.NewTransaction()
	tx.LockTime = borgrec.CarrierLockTime
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: src.Satoshis, LockingScript: &ls})
	id := chainhash.Hash(*tree.TxID())
	tx.AddInput(&transaction.TransactionInput{SourceTXID: &id, SourceTxOutIndex: vout, SequenceNumber: 0})
	tx.Inputs[0].SetSourceTxOutput(src)
	u := &unlock{ctx: ctx, keys: []*Keys{issuer}, keyID: borgrec.KeyCarrier, form: one}
	us, err := u.Sign(tx, 0)
	if err != nil {
		return nil, err
	}
	tx.Inputs[0].UnlockingScript = us
	return tx, nil
}
