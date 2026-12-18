// Package readertest is a chain, a host, a spend source and headers in
// memory, for the reader's and enforce's tests and the authz-v2 vectors.
// Each transaction is mined alone in its block, so its Merkle root is its
// txid.
package readertest

import (
	"bytes"
	"sort"

	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/pushdrop"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
	"github.com/lightwebinc/borg/reader"
)

// World is the chain as it is, and what each party answers of it.
type World struct {
	// Tip is the header tip of the reader and the chain.
	Tip uint32
	// Lag is how many blocks behind Tip the spend source answers
	// "unspent" as of.
	Lag uint32
	// Fork, when set, gives the spend source's blocks other hashes than
	// the reader's: its "unspent" names blocks the reader does not have.
	Fork bool
	// SendTx: the spend source answers the spending transaction, not only
	// its txid.
	SendTx bool
	// SpendErr, when set, is the spend source's answer to everything.
	SpendErr error

	txs      map[[32]byte]*transaction.Transaction
	heights  map[[32]byte]uint32
	spends   map[[borgrec.OriginLen]byte][32]byte
	pending  map[[borgrec.OriginLen]byte]bool
	withheld map[[32]byte]bool
	carriers map[[32]byte]*transaction.Transaction
	hidden   map[[32]byte]bool
	// Asked counts the spend source's answers.
	Asked int
}

// New is an empty world.
func New() *World {
	return &World{
		txs: map[[32]byte]*transaction.Transaction{}, heights: map[[32]byte]uint32{},
		spends: map[[borgrec.OriginLen]byte][32]byte{}, pending: map[[borgrec.OriginLen]byte]bool{},
		withheld: map[[32]byte]bool{}, carriers: map[[32]byte]*transaction.Transaction{}, hidden: map[[32]byte]bool{},
	}
}

// Mine mines a copy of tx alone in a block at height and raises Tip to it.
func (w *World) Mine(tx *transaction.Transaction, height uint32) [32]byte {
	c, err := transaction.NewTransactionFromBytes(tx.Bytes())
	if err != nil {
		panic(err)
	}
	id := borgrec.Txid(c)
	h := chainhash.Hash(id)
	yes := true
	c.MerklePath = transaction.NewMerklePath(height, [][]*transaction.PathElement{{{Offset: 0, Hash: &h, Txid: &yes}}})
	w.txs[id], w.heights[id] = c, height
	for _, in := range c.Inputs {
		var t [32]byte
		copy(t[:], in.SourceTXID[:])
		w.spends[borgrec.Outpoint(t, in.SourceTxOutIndex)] = id
	}
	if height > w.Tip {
		w.Tip = height
	}
	return id
}

// Unmined records an unmined spend of an outpoint.
func (w *World) Unmined(o [borgrec.OriginLen]byte) { w.pending[o] = true }

// Withhold makes every host withhold a mined transaction.
func (w *World) Withhold(txid [32]byte) { w.withheld[txid] = true }

// Release undoes Withhold.
func (w *World) Release(txid [32]byte) { delete(w.withheld, txid) }

// Publish makes a carrier answerable by hosts; tree is its funding tree.
func (w *World) Publish(c, tree *transaction.Transaction) [32]byte {
	cc, err := transaction.NewTransactionFromBytes(c.Bytes())
	if err != nil {
		panic(err)
	}
	cc.Inputs[0].SourceTransaction = tree
	id := borgrec.Txid(cc)
	w.carriers[id] = cc
	return id
}

// ErrBEEF is a submission that is not exactly what the hosts admit
// (docs/host.md): a carrier with its funding tree, and for a group record
// past gseq 0 also its predecessor carrier and that one's tree; a token
// mined, with the transactions its rule reads, each mined.
var ErrBEEF = errors.New("readertest: beef")

// Submit is a submission as a v2 host takes it: c with sources, exactly
// the transactions admission needs, else ErrBEEF. A carrier and its
// predecessor go unproven, then the carrier is published; a predecessor
// must be a carrier the world holds, or one among the sources. A token
// and every source must be mined in the world, as the host wants each
// proven (index.TokenNeeds names them): a token sent before its block is
// refused here as the hosts refuse it.
func (w *World) Submit(c *transaction.Transaction, sources ...*transaction.Transaction) error {
	if c.LockTime != borgrec.CarrierLockTime {
		return w.submitToken(c, sources)
	}
	if len(c.Inputs) != 1 || c.Inputs[0].SourceTXID == nil {
		return fmt.Errorf("%w: a carrier has one input", ErrBEEF)
	}
	if c.MerklePath != nil {
		return fmt.Errorf("%w: a carrier proven", ErrBEEF)
	}
	by := map[chainhash.Hash]*transaction.Transaction{}
	for _, s := range sources {
		id := *s.TxID()
		if by[id] != nil {
			return fmt.Errorf("%w: %s twice", ErrBEEF, id)
		}
		by[id] = s
	}
	treeID := *c.Inputs[0].SourceTXID
	want := map[chainhash.Hash]bool{treeID: true}
	if len(c.Outputs) == 1 && c.Outputs[0].LockingScript != nil && borgrec.Classify(*c.Outputs[0].LockingScript) == borgrec.KindGroup {
		rec, _ := pushdrop.FirstPush(*c.Outputs[0].LockingScript)
		if g, err := borgrec.DecodeGroup(rec); err == nil && g != nil && g.Seq > 0 {
			pid := chainhash.Hash(g.Prev)
			pred := by[pid]
			if pred == nil || len(pred.Inputs) != 1 || pred.Inputs[0].SourceTXID == nil {
				return fmt.Errorf("%w: a group record past gseq 0 is submitted with its predecessor's carrier", ErrBEEF)
			}
			if pred.MerklePath != nil {
				return fmt.Errorf("%w: a predecessor carrier proven", ErrBEEF)
			}
			want[pid], want[*pred.Inputs[0].SourceTXID] = true, true
		}
	}
	if len(by) != len(want) {
		return fmt.Errorf("%w: %d transactions, the carrier needs %d", ErrBEEF, len(by), len(want))
	}
	for id := range by {
		if !want[id] {
			return fmt.Errorf("%w: %s is not needed", ErrBEEF, id)
		}
	}
	w.Publish(c, by[treeID])
	return nil
}

// submitToken holds a token submission to the host's token shape: the
// token and the transactions its rule reads, each once and each mined.
func (w *World) submitToken(t *transaction.Transaction, sources []*transaction.Transaction) error {
	tok, err := borgrec.ReadToken(t)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBEEF, err)
	}
	_, need, err := index.TokenNeeds(t, tok.Org)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBEEF, err)
	}
	want := map[chainhash.Hash]bool{}
	for _, id := range need {
		want[id] = true
	}
	got := map[chainhash.Hash]bool{}
	for _, s := range sources {
		id := *s.TxID()
		if got[id] {
			continue // a source given twice goes once (netadapter merges)
		}
		got[id] = true
		if !want[id] {
			return fmt.Errorf("%w: %s is not needed", ErrBEEF, id)
		}
	}
	if len(got) != len(want) {
		return fmt.Errorf("%w: %d transactions, the token needs %d", ErrBEEF, len(got), len(want))
	}
	for _, id := range append([]chainhash.Hash{*t.TxID()}, need...) {
		if _, mined := w.heights[[32]byte(id)]; !mined {
			return fmt.Errorf("%w: %s unproven, and a token's submission carries every transaction proven", ErrBEEF, id)
		}
	}
	return nil
}

// HideCarrier makes every host withhold a carrier.
func (w *World) HideCarrier(c [32]byte) { w.hidden[c] = true }

// Height is the height a mined transaction was mined at.
func (w *World) Height(txid [32]byte) uint32 { return w.heights[txid] }

func blockHash(height uint32, fork bool) chainhash.Hash {
	var b [5]byte
	binary.BigEndian.PutUint32(b[:4], height)
	if fork {
		b[4] = 1
	}
	return chainhash.Hash(sha256.Sum256(b[:]))
}

// Headers is the reader's header chain.
func (w *World) Headers() reader.Headers { return headers{w} }

// Host is a host that answers everything not withheld.
func (w *World) Host() reader.Host { return host{w} }

// Spends is the spend source.
func (w *World) Spends() reader.Spends { return spends{w} }

// Reader is a reader of the world with one host.
func (w *World) Reader() *reader.Reader {
	return &reader.Reader{Hosts: []reader.Host{w.Host()}, Spends: w.Spends(), Headers: w.Headers()}
}

type headers struct{ w *World }

func (h headers) IsValidRootForHeight(_ context.Context, root *chainhash.Hash, height uint32) (bool, error) {
	id := [32]byte(*root)
	t, ok := h.w.heights[id]
	return ok && t == height && height <= h.w.Tip, nil
}

func (h headers) CurrentHeight(context.Context) (uint32, error) { return h.w.Tip, nil }

func (h headers) HashAt(_ context.Context, height uint32) (chainhash.Hash, error) {
	if height > h.w.Tip {
		return chainhash.Hash{}, errors.New("readertest: above the tip")
	}
	return blockHash(height, false), nil
}

type host struct{ w *World }

func (h host) Transactions(_ context.Context, ids [][32]byte) ([]*transaction.Transaction, error) {
	var out []*transaction.Transaction
	for _, id := range ids {
		if tx, ok := h.w.txs[id]; ok && !h.w.withheld[id] && h.w.heights[id] <= h.w.Tip {
			out = append(out, tx)
		}
	}
	return out, nil
}

func (h host) Chain(_ context.Context, hall string, origin [borgrec.OriginLen]byte) ([]*transaction.Transaction, error) {
	var out []*transaction.Transaction
	for id, tx := range h.w.txs {
		if h.w.withheld[id] || h.w.heights[id] > h.w.Tip {
			continue
		}
		if t, err := borgrec.ReadToken(tx); err == nil && t.Org.Hall == hall && t.Org.Origin == origin {
			out = append(out, tx)
		}
	}
	return out, nil
}

func (h host) Carrier(_ context.Context, _ string, _ [borgrec.OriginLen]byte, c [32]byte) (*transaction.Transaction, error) {
	if h.w.hidden[c] {
		return nil, nil
	}
	return h.w.carriers[c], nil
}

type spends struct{ w *World }

func (s spends) Spend(_ context.Context, o [borgrec.OriginLen]byte) (reader.Spend, error) {
	w := s.w
	w.Asked++
	if w.SpendErr != nil {
		return reader.Spend{}, w.SpendErr
	}
	if id, ok := w.spends[o]; ok && w.heights[id] <= w.Tip {
		sp := reader.Spend{Spent: true, Txid: id}
		if w.SendTx {
			sp.By = w.txs[id]
		}
		return sp, nil
	}
	at := w.Tip - min(w.Lag, w.Tip)
	return reader.Spend{AsOf: blockHash(at, w.Fork), AsOfHeight: at, Pending: w.pending[o]}, nil
}

// Dump is the world as vector hex: each mined transaction under
// "<txid>@<height>" ("withheld:" first when hosts withhold it), each
// carrier under "carrier:<commitment>" ("hidden-carrier:" when hosts
// withhold it), each funding tree under "tree:<txid>", and each
// unmined spend under "pending:<outpoint>" with an empty value.
func (w *World) Dump() map[string]string {
	out := map[string]string{}
	for id, tx := range w.txs {
		k := fmt.Sprintf("%x@%d", id, w.heights[id])
		if w.withheld[id] {
			k = "withheld:" + k
		}
		out[k] = hex.EncodeToString(tx.Bytes())
	}
	for id, tx := range w.carriers {
		k := "carrier:"
		if w.hidden[id] {
			k = "hidden-carrier:"
		}
		out[fmt.Sprintf("%s%x", k, id)] = hex.EncodeToString(tx.Bytes())
		tree := tx.Inputs[0].SourceTransaction
		out[fmt.Sprintf("tree:%x", borgrec.Txid(tree))] = hex.EncodeToString(tree.Bytes())
	}
	for o := range w.pending {
		out[fmt.Sprintf("pending:%x", o)] = ""
	}
	return out
}

// Held is what every host holds: the mined transactions, lowest height
// first (txid order within a height), and the published carriers, txid
// order; withheld and hidden ones left out.
func (w *World) Held() (mined, carriers []*transaction.Transaction) {
	for id, tx := range w.txs {
		if !w.withheld[id] {
			mined = append(mined, tx)
		}
	}
	sort.Slice(mined, func(i, j int) bool {
		a, b := borgrec.Txid(mined[i]), borgrec.Txid(mined[j])
		if w.heights[a] != w.heights[b] {
			return w.heights[a] < w.heights[b]
		}
		return bytes.Compare(a[:], b[:]) < 0
	})
	for id, c := range w.carriers {
		if !w.hidden[id] {
			carriers = append(carriers, c)
		}
	}
	sort.Slice(carriers, func(i, j int) bool {
		a, b := borgrec.Txid(carriers[i]), borgrec.Txid(carriers[j])
		return bytes.Compare(a[:], b[:]) < 0
	})
	return mined, carriers
}
