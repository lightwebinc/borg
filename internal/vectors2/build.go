// Package vectors2 generates the version 2 golden vectors under
// testdata/vectors from the codec in borgrec, and is the builder the
// package's own tests use. Every value is derived from fixed stand-ins
// (public test keys, hashes of labels for anything a client draws at
// random) and signatures are deterministic, so the files are reproducible
// byte for byte.
//
// The transactions model the contract's shapes, not a wallet's: they carry
// no funding input for the fee and no change output.
package vectors2

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	sighash "github.com/bsv-blockchain/go-sdk/transaction/sighash"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
)

// Hall is the vectors' hall identifier; its suffix is a fixed example.
const Hall = "example_hall_vkqzmtrwxp"

// Created is the vectors' fixed time, 2027-01-01T00:00:00Z.
const Created = 1798761600

// Party is one public test identity: 32 bytes of one value as the private
// key. Never for real use.
type Party struct {
	Name string
	Priv *ec.PrivateKey
}

func party(name string, b byte) Party {
	k, _ := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{b}, 32))
	return Party{Name: name, Priv: k}
}

// The parties.
var (
	Root     = party("root", 0x61)
	NewRoot  = party("new-root", 0x62)
	Recovery = party("recovery", 0x63)
	Thief    = party("thief", 0x64)
	Other    = party("other-root", 0x65)
	// Devices are the signers, in no particular key order.
	Devices = func() []Party {
		out := make([]Party, 9)
		for i := range out {
			out[i] = party(fmt.Sprintf("device-%d", i+1), byte(0x71+i))
		}
		return out
	}()
)

// Pub is the party's compressed identity key.
func (p Party) Pub() []byte { return p.Priv.PubKey().Compressed() }

var anyone = wallet.Counterparty{Type: wallet.CounterpartyTypeAnyone}

// Child is the party's private key under [1, "borg organisation"] and keyID.
func (p Party) Child(keyID string) *ec.PrivateKey {
	k, err := wallet.NewKeyDeriver(p.Priv).DerivePrivateKey(borgrec.Protocol, keyID, anyone)
	if err != nil {
		panic(err)
	}
	return k
}

// Label is the fixed stand-in for a random value: SHA-256 of a label.
func Label(format string, a ...any) [32]byte {
	return sha256.Sum256([]byte("borg/vector2/" + fmt.Sprintf(format, a...)))
}

// GroupID is a group identifier: the first 16 bytes of a label.
func GroupID(name string) [16]byte {
	l := Label("group/%s", name)
	var id [16]byte
	copy(id[:], l[:16])
	return id
}

func hx(b []byte) string { return hex.EncodeToString(b) }

// TxHex is the transaction's serialization in hexadecimal.
func TxHex(tx *transaction.Transaction) string { return hx(tx.Bytes()) }

func mustScript(b []byte, err error) *script.Script {
	if err != nil {
		panic(err)
	}
	s := script.Script(b)
	return &s
}

func push(b []byte) []byte {
	switch {
	case len(b) <= 75:
		return append([]byte{byte(len(b))}, b...)
	default:
		return append([]byte{script.OpPUSHDATA1, byte(len(b))}, b...)
	}
}

// Unlock forms. Each takes the input's signatures, sighash byte included.
type Unlock func(sigs [][]byte) []byte

// UnlockOne is `<signature>`: a funding output, an anchor, a recovery
// anchor, and the root's branch of the no-signer token form.
func UnlockOne(sigs [][]byte) []byte { return push(sigs[0]) }

// UnlockRoot is `<signature> OP_1`: the root's branch of a token output
// that has signers.
func UnlockRoot(sigs [][]byte) []byte { return append(push(sigs[0]), script.Op1) }

// UnlockSigners is `OP_0 <sig> ... <sig> OP_0`: the signers' branch.
func UnlockSigners(sigs [][]byte) []byte {
	out := []byte{script.Op0}
	for _, s := range sigs {
		out = append(out, push(s)...)
	}
	return append(out, script.Op0)
}

// UnlockSignersLong is UnlockSigners with every signature pushed by
// OP_PUSHDATA1: the same signatures, another encoding, another txid.
func UnlockSignersLong(sigs [][]byte) []byte {
	out := []byte{script.Op0}
	for _, s := range sigs {
		out = append(append(out, script.OpPUSHDATA1, byte(len(s))), s...)
	}
	return append(out, script.Op0)
}

// In is one input of a built transaction: the output it spends, the keys
// that sign it, the form of its unlocking script and the sighash byte.
type In struct {
	Tx      *transaction.Transaction
	Vout    uint32
	Keys    []*ec.PrivateKey
	Unlock  Unlock
	SigHash byte // 0 means 0x41
}

func finish(tx *transaction.Transaction, ins []In) *transaction.Transaction {
	for _, in := range ins {
		id := chainhash.Hash(*in.Tx.TxID())
		tx.AddInput(&transaction.TransactionInput{SourceTXID: &id, SourceTxOutIndex: in.Vout, SequenceNumber: 0xffffffff})
		tx.Inputs[len(tx.Inputs)-1].SetSourceTxOutput(in.Tx.Outputs[in.Vout])
	}
	for i, in := range ins {
		flag := in.SigHash
		if flag == 0 {
			flag = borgrec.SigHashType
		}
		digest, err := tx.CalcInputSignatureHash(uint32(i), sighash.Flag(flag))
		if err != nil {
			panic(err)
		}
		sigs := make([][]byte, len(in.Keys))
		for j, k := range in.Keys {
			s, err := k.Sign(digest)
			if err != nil {
				panic(err)
			}
			sigs[j] = append(s.Serialize(), flag)
		}
		u := script.Script(in.Unlock(sigs))
		tx.Inputs[i].UnlockingScript = &u
	}
	return tx
}

// ChainTree is a stand-in for the root's mined chain funding tree: n
// outputs of `<derive(root, "chain")> OP_CHECKSIG <62 6f 02> OP_DROP`.
func ChainTree(root Party, n int, salt string) *transaction.Transaction {
	tx := transaction.NewTransaction()
	l := Label("chain-tree/%s", salt)
	id := chainhash.Hash(l)
	u := script.Script{script.Op0}
	tx.AddInput(&transaction.TransactionInput{SourceTXID: &id, SequenceNumber: 0xffffffff, UnlockingScript: &u})
	for i := 0; i < n; i++ {
		tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1000, LockingScript: mustScript(borgrec.ChainFundingScript(root.Pub()))})
	}
	return tx
}

// FieldSig signs a token's fields (the tag, then the record) with key.
func FieldSig(key *ec.PrivateKey, rec []byte) []byte {
	d := sha256.Sum256(append(append([]byte(nil), borgrec.TagToken...), rec...))
	s, err := key.Sign(d[:])
	if err != nil {
		panic(err)
	}
	return s.Serialize()
}

// Token builds a token transaction for the record o: the token output, and
// for a root token its anchor and, when o names a recovery key, its
// recovery anchor. fieldKey signs the fields.
func Token(o *borgrec.Org, fieldKey *ec.PrivateKey, ins ...In) *transaction.Transaction {
	return TokenWith(o, fieldKey, nil, ins...)
}

// TokenWith is Token with the outputs bent by mut before the inputs sign
// them, for near misses.
func TokenWith(o *borgrec.Org, fieldKey *ec.PrivateKey, mut func(tx *transaction.Transaction), ins ...In) *transaction.Transaction {
	rec, err := o.Encode()
	if err != nil {
		panic(fmt.Sprintf("vectors2: %v", err))
	}
	tx := transaction.NewTransaction()
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.TokenScript(o, rec, FieldSig(fieldKey, rec)))})
	if o.IsRoot() {
		tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.AnchorScript(o.Org))})
		if len(o.Recovery) != 0 {
			tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: mustScript(borgrec.RecoveryScript(o.Recovery))})
		}
	}
	if mut != nil {
		mut(tx)
	}
	return finish(tx, ins)
}

// Mem is an in-memory borgrec.View: mined transactions with heights, and
// the spends they make.
type Mem struct {
	txs     map[[32]byte]*transaction.Transaction
	heights map[[32]byte]uint32
	spends  map[[borgrec.OriginLen]byte][32]byte
	TipAt   uint32
}

// NewMem is an empty view.
func NewMem() *Mem {
	return &Mem{txs: map[[32]byte]*transaction.Transaction{}, heights: map[[32]byte]uint32{}, spends: map[[borgrec.OriginLen]byte][32]byte{}}
}

// Mine adds tx at height and raises the tip to it.
func (m *Mem) Mine(tx *transaction.Transaction, height uint32) *transaction.Transaction {
	id := borgrec.Txid(tx)
	m.txs[id], m.heights[id] = tx, height
	for _, in := range tx.Inputs {
		var t [32]byte
		copy(t[:], in.SourceTXID[:])
		m.spends[borgrec.Outpoint(t, in.SourceTxOutIndex)] = id
	}
	if height > m.TipAt {
		m.TipAt = height
	}
	return tx
}

// Tx implements borgrec.View.
func (m *Mem) Tx(txid [32]byte) (*transaction.Transaction, uint32, bool) {
	tx, ok := m.txs[txid]
	return tx, m.heights[txid], ok
}

// Spender implements borgrec.View: every outpoint is answered.
func (m *Mem) Spender(o [borgrec.OriginLen]byte) ([32]byte, bool, bool) {
	id, ok := m.spends[o]
	return id, ok, true
}

// Tip implements borgrec.View.
func (m *Mem) Tip() uint32 { return m.TipAt }

// Clone is a copy of the view, to mine a different continuation on.
func (m *Mem) Clone() *Mem {
	out := NewMem()
	out.TipAt = m.TipAt
	for k, v := range m.txs {
		out.txs[k] = v
	}
	for k, v := range m.heights {
		out.heights[k] = v
	}
	for k, v := range m.spends {
		out.spends[k] = v
	}
	return out
}

// Signers names the parties as signers, each with perms, ascending by key.
func Signers(perms []string, ps ...Party) []borgrec.Signer {
	out := make([]borgrec.Signer, len(ps))
	for i, p := range ps {
		out[i] = borgrec.Signer{Key: p.Pub(), Permissions: append([]string(nil), perms...)}
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if bytes.Compare(out[j].Key, out[i].Key) < 0 {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// Position is the 1-based position of p among signers, or 0.
func Position(signers []borgrec.Signer, p Party) uint64 {
	for i, s := range signers {
		if bytes.Equal(s.Key, p.Pub()) {
			return uint64(i + 1)
		}
	}
	return 0
}

// Apply writes into f the count and root of the state `before` with add
// and remove applied, and returns that state.
func Apply(before borgrec.State, add, remove []borgrec.Entry) (borgrec.SetField, borgrec.State) {
	after := before.Clone()
	for _, e := range remove {
		delete(after, e.Commitment)
	}
	for _, e := range add {
		after[e.Commitment] = e.Qualifier
	}
	sortEntries(add)
	sortEntries(remove)
	return borgrec.SetField{Count: uint64(len(after)), Root: after.Root(), Add: add, Remove: remove}, after
}

func sortEntries(a []borgrec.Entry) {
	for i := range a {
		for j := i + 1; j < len(a); j++ {
			if bytes.Compare(a[j].Commitment[:], a[i].Commitment[:]) < 0 {
				a[i], a[j] = a[j], a[i]
			}
		}
	}
}

// Empty is the four empty set fields.
func Empty() [4]borgrec.SetField {
	var out [4]borgrec.SetField
	for k := range out {
		out[k].Root = borgrec.EmptyRoot()
	}
	return out
}

// Keep is the four set fields of a token that changes nothing after the
// state st.
func Keep(st *borgrec.Sets) [4]borgrec.SetField {
	var out [4]borgrec.SetField
	for k := range out {
		out[k] = borgrec.SetField{Count: uint64(len(st.State[k])), Root: st.State[k].Root()}
	}
	return out
}

// Hide withholds a mined transaction: the view still answers which
// transaction spent an outpoint, and no longer has that transaction.
func (m *Mem) Hide(txid [32]byte) { delete(m.txs, txid) }

// Before is the unlock u after one more push made from the signatures: a
// push the lock never reads.
func Before(extra func(sigs [][]byte) []byte, u Unlock) Unlock {
	return func(sigs [][]byte) []byte { return append(push(extra(sigs)), u(sigs)...) }
}

// SameSig is the first signature again.
func SameSig(sigs [][]byte) []byte { return sigs[0] }

// OtherSigHash is the first signature with sighash byte 0x01 in place of
// its own: a push shaped like a signature that signs nothing here.
func OtherSigHash(sigs [][]byte) []byte {
	return append(append([]byte(nil), sigs[0][:len(sigs[0])-1]...), 0x01)
}
