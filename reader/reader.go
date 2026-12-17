// Package reader reads an organization of the version 2 contract
// (docs/spec.md sections 7 and 8) and trusts no host for any of it.
//
// A reader walks from the seq 0 token that spends the organization's
// origin, along the anchor spine and the recovery choice, to the latest
// root token, and from it through well-formed steps to the canonical tip
// (borgrec.Walk). Every move is a spend that the reader's spend source
// answers and a mined transaction the reader judges itself: a host is asked
// only for bytes, and each transaction it answers is held to the reader's
// own headers. The state is then folded from the tip (borgrec.Folder), and
// the carriers the state commits are read by commitment and checked from
// their bytes.
//
// What a reader needs from the outside, and what it trusts each for:
//
//   - Hosts answer transactions and carriers. Trusted for nothing: an
//     answer that does not verify is dropped, and a host that withholds one
//     can only leave the reader unverified, or a verdict narrower.
//   - A spend source answers an outpoint with the mined transaction that
//     spent it, or positively "unspent" as of a block. Trusted to answer;
//     every spending transaction is still judged here, an "unspent" counts
//     only when its block is on the reader's header chain and at most 3
//     blocks behind its tip, and only a mined spend moves anything.
//   - Headers are the reader's own.
//   - A Memory keeps what the reader has seen: the walk it last held for
//     an organization (descent) and the highest gseq and epoch it has seen
//     per group (no going back).
//
// The host's wire questions are not this package's: Host is the seam an
// ls_borg client fills.
package reader

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/chaintracker"

	"github.com/lightwebinc/borg/borgrec"
)

// Host is what a reader asks of an overlay host. Every answer is verified
// by the reader; an empty answer means only that the host holds nothing.
type Host interface {
	// Transactions answers mined transactions by txid, each with its
	// Merkle path (tx.MerklePath). A txid the host does not hold is left
	// out.
	Transactions(ctx context.Context, txids [][32]byte) ([]*transaction.Transaction, error)
	// Chain answers the transactions the host holds of the organization
	// [hall, origin]: its tokens, canonical and voided, each with its Merkle
	// path. It is a hint that saves round trips: the walk asks for anything
	// else it needs by txid.
	Chain(ctx context.Context, hall string, origin [borgrec.OriginLen]byte) ([]*transaction.Transaction, error)
	// Carrier answers the carrier whose commitment is c, with its funding
	// tree as the source transaction of its one input
	// (tx.Inputs[0].SourceTransaction), or nil when the host holds none.
	Carrier(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, c [32]byte) (*transaction.Transaction, error)
}

// Spend is a spend source's answer for one outpoint.
type Spend struct {
	// Spent is true when a mined transaction spends the outpoint. Txid
	// names it; By, when the source has it, is that transaction with its
	// Merkle path. Without By the reader asks the hosts for it, and a
	// spender no one answers is no answer.
	Spent bool
	Txid  [32]byte
	By    *transaction.Transaction
	// When Spent is false, AsOf and AsOfHeight name the block the answer
	// "unspent" is as of, and Pending is true when the source has seen an
	// unmined transaction that spends the outpoint.
	AsOf       chainhash.Hash
	AsOfHeight uint32
	Pending    bool
}

// Spends answers outpoints. An error is no answer.
type Spends interface {
	Spend(ctx context.Context, outpoint [borgrec.OriginLen]byte) (Spend, error)
}

// Headers is the reader's own header chain.
type Headers interface {
	chaintracker.ChainTracker
	// HashAt is the hash of the block at height on the reader's chain.
	HashAt(ctx context.Context, height uint32) (chainhash.Hash, error)
}

// Errors a read returns.
var (
	// ErrNoOrg: the spend source shows the origin unspent: no organization
	// has been made on it.
	ErrNoOrg = errors.New("reader: no organization spends that origin")
	// ErrRollback: the walk does not descend from the walk the reader held
	// (spec 7.3, "Descent"). The reader keeps what it held.
	ErrRollback = errors.New("reader: the answer does not descend from the chain held")
	// ErrUnverified: the read has no positive answer where it needs one.
	ErrUnverified = errors.New("reader: unverified")
	// ErrUnresolved: a set the question needs is unresolved after the tip.
	ErrUnresolved = errors.New("reader: the set is unresolved")
	// ErrBehind: a group read older than the highest gseq or epoch this
	// reader has seen of it. The group keys nothing for this reader.
	ErrBehind = errors.New("reader: the group is behind what this reader has seen")
	// ErrNoReader: a reader without headers or a spend source.
	ErrNoReader = errors.New("reader: headers and a spend source are required")
)

// Reader reads organizations. Make one and keep it: what it remembers is
// what lets it refuse an older answer.
type Reader struct {
	// Hosts are asked in order; every one is asked for transactions, so a
	// host that withholds one is covered by another that answers it.
	Hosts []Host
	// Spends is the spend source. Required.
	Spends Spends
	// Headers is the reader's own header chain. Required.
	Headers Headers
	// Memory keeps what the reader has seen. Nil is an in-memory one for
	// the life of the Reader.
	Memory Memory
	// Now is the clock for grant and binding expiry; nil is time.Now.
	Now func() time.Time

	once     sync.Once
	mu       sync.Mutex
	final    map[[borgrec.OriginLen]byte]finalAnswer
	carriers map[[32]byte]*borgrec.Carrier
}

func (r *Reader) init() {
	r.once.Do(func() {
		r.final = map[[borgrec.OriginLen]byte]finalAnswer{}
		r.carriers = map[[32]byte]*borgrec.Carrier{}
		if r.Memory == nil {
			r.Memory = NewMemMemory()
		}
	})
}

func (r *Reader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Org is one organization as read: its walk, the state after its tip, and
// what the reader can still ask of it.
type Org struct {
	Hall   string
	Origin [borgrec.OriginLen]byte
	// Walk is the canonical path. Status is Walk.Status: live, halted or
	// unverified.
	Walk   *borgrec.Walked
	Status string
	// Pending is true when the spend source shows an unmined spend of the
	// tip's token output. It changes nothing; a strict service denies on it.
	Pending bool
	// TipHeight is the reader's header tip at the read.
	TipHeight uint32
	// Sets is the state after the tip; nil when Status is unverified.
	Sets *borgrec.Sets
	// Faults name hosts whose answers did not verify. The read rests on
	// what did.
	Faults []error

	r *Reader
}

// Root is the latest root token's txid and RootHeight its height: a verdict
// on this read is as final as that token is old.
func (o *Org) Root() ([32]byte, uint32) { return o.Walk.Root(), o.Walk.RootHeight }

// Read walks the organization [hall, origin] to its canonical tip and folds
// its state. An unverified walk is returned with Status unverified and an
// error wrapping ErrUnverified; a walk that does not descend from the one
// the reader held is ErrRollback, and the reader keeps what it held.
func (r *Reader) Read(ctx context.Context, hall string, origin [borgrec.OriginLen]byte) (*Org, error) {
	if r.Spends == nil || r.Headers == nil {
		return nil, ErrNoReader
	}
	r.init()
	tip, err := r.Headers.CurrentHeight(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: headers: %v", ErrUnverified, err)
	}
	v := &view{ctx: ctx, r: r, tip: tip, txs: map[[32]byte]mined{}, spends: map[[borgrec.OriginLen]byte]spendAnswer{}}
	o := &Org{Hall: hall, Origin: origin, TipHeight: tip, Status: borgrec.StatusUnverified, r: r}

	// The seq 0 token is whatever spends the origin: the spend source says
	// which, and Walk judges it.
	first, err := r.Spends.Spend(ctx, origin)
	if err != nil {
		return o, fmt.Errorf("%w: the origin's spend: %v", ErrUnverified, err)
	}
	if !first.Spent {
		if !v.freshUnspent(first) {
			return o, fmt.Errorf("%w: the origin's spend answer is not fresh", ErrUnverified)
		}
		return o, ErrNoOrg
	}
	for _, h := range r.Hosts {
		txs, err := h.Chain(ctx, hall, origin)
		if err != nil {
			o.Faults = append(o.Faults, err)
			continue
		}
		for _, tx := range txs {
			v.admit(tx)
		}
	}

	firstID, ok := v.spender(first)
	if !ok {
		return o, fmt.Errorf("%w: the origin's spender is not held or does not verify", ErrUnverified)
	}
	w := borgrec.Walk(v, firstID)
	o.Walk, o.Status, o.Faults = w, w.Status, append(o.Faults, v.faults...)
	if w.Status == borgrec.StatusUnverified {
		return o, ErrUnverified
	}
	if w.TipOrg == nil || w.TipOrg.Hall != hall || w.TipOrg.Origin != origin {
		o.Status = borgrec.StatusUnverified
		return o, fmt.Errorf("%w: the origin's spender is not a token of [%s, origin]", ErrUnverified, hall)
	}
	if held, ok := r.Memory.Held(hall, origin); ok && !descends(held, w) {
		o.Status = borgrec.StatusUnverified
		return o, ErrRollback
	}
	r.settle(v, w)
	if a, ok := v.spends[borgrec.Outpoint(w.Tip, borgrec.VoutToken)]; ok {
		o.Pending = a.pending
	}
	sets, ok := borgrec.NewFolder(v).After(w.Tip)
	if !ok {
		o.Status = borgrec.StatusUnverified
		return o, fmt.Errorf("%w: a token the fold needs is not held", ErrUnverified)
	}
	o.Sets = sets
	if err := r.Memory.Hold(hall, origin, Held{Spine: w.Spine, Steps: w.Steps, Tip: w.Tip}); err != nil {
		return o, err
	}
	return o, nil
}

// descends is borgrec.Descends with one more rule for a reader that held a
// walk under the same latest root token: the new walk must not end before
// the held tip. A mined spend stays spent, so an honest walk never does.
func descends(held Held, next *borgrec.Walked) bool {
	h := &borgrec.Walked{Spine: held.Spine, Steps: held.Steps, Tip: held.Tip, Status: borgrec.StatusLive}
	if !borgrec.Descends(h, next) {
		return false
	}
	if len(held.Spine) == 0 || next.Root() != held.Spine[len(held.Spine)-1] {
		return true
	}
	if len(next.Steps) < len(held.Steps) {
		return false
	}
	for i, id := range held.Steps {
		if next.Steps[i] != id {
			return false
		}
	}
	return true
}
