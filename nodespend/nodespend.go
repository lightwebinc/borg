// Package nodespend is a reader.Spends over a node's chain views (bcommon
// nodeapi): the spender of an outpoint, with its transaction and proof
// when the node gives them, or "unspent" as of a block the node named.
//
// The reader trusts a spend source to answer, and checks the rest: every
// spending transaction is judged against the reader's headers, and an
// "unspent" counts only when its block is on the reader's header chain and
// at most 3 blocks behind its tip (spec 7.3). So the one thing this adapter
// must get right is the block an "unspent" is as of. It reads the node's
// tip BEFORE it asks about the outpoint: whatever the node answers after
// that was true of a chain at least that long. A tip read after the answer
// could name a block the answer never saw.
//
// The tip must come from the same backend as the spend answer: a spend
// answer from one node and a tip from another proves nothing.
package nodespend

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bsv-blockchain/go-sdk/chainhash"

	"github.com/lightwebinc/bcommon/guard"
	"github.com/lightwebinc/bcommon/nodeapi"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/reader"
)

// Tip is a backend's best block, by hash and height.
type Tip interface {
	Tip(ctx context.Context) (chainhash.Hash, uint32, error)
}

// TipFunc is a function as a Tip.
type TipFunc func(ctx context.Context) (chainhash.Hash, uint32, error)

// Tip is the function's answer.
func (f TipFunc) Tip(ctx context.Context) (chainhash.Hash, uint32, error) { return f(ctx) }

// AssetTip is the best header of a node's asset API, checked to hash to
// its hash.
func AssetTip(a *nodeapi.Asset) Tip {
	return TipFunc(func(ctx context.Context) (chainhash.Hash, uint32, error) {
		h, err := a.BestHeader(ctx)
		if err != nil {
			return chainhash.Hash{}, 0, err
		}
		if err := h.Check(); err != nil {
			return chainhash.Hash{}, 0, err
		}
		hash, err := chainhash.NewHashFromHex(h.Hash)
		if err != nil {
			return chainhash.Hash{}, 0, err
		}
		return *hash, h.Height, nil
	})
}

// MaxTx bounds a spending transaction read from the node.
const MaxTx = 1 << 20

// Source answers outpoints from a node.
type Source struct {
	// Spends names an outpoint's spender, "" when unspent. Required.
	Spends nodeapi.SpendSource
	// Tip is the same backend's best block. Required: without it no
	// "unspent" can name its block.
	Tip Tip
	// Tx and Proofs, when set, give the spender's bytes and proof, which
	// saves the reader asking its hosts. A spender they do not give is
	// still answered by txid.
	Tx     nodeapi.TxSource
	Proofs nodeapi.ProofSource
}

var _ reader.Spends = (*Source)(nil)

// ErrUnverified is a "spent" answer without a spender the reader can check.
var ErrUnverified = errors.New("nodespend: spender not verifiable")

// ErrNoSource is a Source missing what it needs.
var ErrNoSource = errors.New("nodespend: a spend source and the same backend's tip are required")

// Spend implements reader.Spends.
//
// Spent: the node names a spender and it is mined (Proofs answers it, or
// no proof source is given and the reader judges it). Not mined: unspent
// as of the tip, Pending. Unspent: as of the tip read first. Any error is
// no answer.
func (s *Source) Spend(ctx context.Context, o [borgrec.OriginLen]byte) (reader.Spend, error) {
	if s.Spends == nil || s.Tip == nil {
		return reader.Spend{}, ErrNoSource
	}
	asOf, height, err := s.Tip.Tip(ctx)
	if err != nil {
		return reader.Spend{}, fmt.Errorf("nodespend: tip: %w", err)
	}
	var txid [32]byte
	copy(txid[:], o[:32])
	vout := uint32(o[32]) | uint32(o[33])<<8 | uint32(o[34])<<16 | uint32(o[35])<<24
	by, err := s.Spends.Spender(ctx, chainhash.Hash(txid).String(), vout)
	if err != nil {
		return reader.Spend{}, err
	}
	if by == "" {
		return reader.Spend{AsOf: asOf, AsOfHeight: height}, nil
	}
	h, err := chainhash.NewHashFromHex(strings.ToLower(by))
	if err != nil {
		return reader.Spend{}, fmt.Errorf("nodespend: the node named a spender that is not a txid")
	}
	var id [32]byte
	copy(id[:], h[:])
	out := reader.Spend{Spent: true, Txid: id}
	if s.Proofs == nil {
		// No way to tell mined from not here: the reader asks its hosts
		// for the spender, and a spender no one answers mined is no
		// answer.
		return out, nil
	}
	mp, _, err := s.Proofs.Proof(ctx, h.String())
	switch {
	case errors.Is(err, nodeapi.ErrNotMined):
		// An unmined spend moves nothing: unspent as of the tip read
		// first, with the spend pending.
		return reader.Spend{AsOf: asOf, AsOfHeight: height, Pending: true}, nil
	case err != nil:
		return reader.Spend{}, err
	}
	if s.Tx != nil {
		if raw, err := s.Tx.TxRaw(ctx, h.String()); err == nil {
			if tx, err := guard.ParseTransaction(raw, MaxTx); err == nil && tx.TxID().IsEqual(h) {
				tx.MerklePath = mp
				out.By = tx
			}
		}
	}
	return out, nil
}

// Spenders is several independent spend sources as one: every source is
// asked, and one honest source is enough. A "spent" counts only when the
// source hands over the spender the reader can check: a mined transaction
// (with its Merkle path) whose txid is the one named and that spends the
// outpoint. The first such answer wins, since a spend stays spent and the
// reader verifies the proof itself. A "spent" without one is no answer, so
// a source that lies cannot hide an honest "unspent". Otherwise the
// "unspent" as of the highest block wins, so one source that lags cannot
// hold the reader back. Pending is kept if any source saw an unmined
// spend.
type Spenders []reader.Spends

// Spend implements reader.Spends.
func (ss Spenders) Spend(ctx context.Context, o [borgrec.OriginLen]byte) (reader.Spend, error) {
	var errs []error
	var best *reader.Spend
	pending := false
	for _, s := range ss {
		a, err := s.Spend(ctx, o)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if a.Spent {
			if Verifiable(a, o) {
				return a, nil
			}
			errs = append(errs, fmt.Errorf("%w: spender %x", ErrUnverified, a.Txid))
			continue
		}
		pending = pending || a.Pending
		if best == nil || a.AsOfHeight > best.AsOfHeight {
			best = &a
		}
	}
	if best == nil {
		if len(errs) == 0 {
			return reader.Spend{}, ErrNoSource
		}
		return reader.Spend{}, errors.Join(errs...)
	}
	best.Pending = pending
	return *best, nil
}

// Verifiable reports whether a "spent" answer carries a spender the reader
// can check: a transaction with a Merkle path, whose txid is the one named,
// that spends o.
func Verifiable(a reader.Spend, o [borgrec.OriginLen]byte) bool {
	if !a.Spent || a.By == nil || a.By.MerklePath == nil || [32]byte(*a.By.TxID()) != a.Txid {
		return false
	}
	for _, in := range a.By.Inputs {
		if in.SourceTXID != nil && borgrec.Outpoint([32]byte(*in.SourceTXID), in.SourceTxOutIndex) == o {
			return true
		}
	}
	return false
}
