package reader

import (
	"context"
	"errors"
	"fmt"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
)

type mined struct {
	tx     *transaction.Transaction
	height uint32
}

type spendAnswer struct {
	by       [32]byte
	spent    bool
	answered bool
	pending  bool
	asOf     uint32
}

// finalAnswer is a recovery anchor's answer that no later block changes
// (spec section 8): unspent as of a block 1,008 above its root token's
// successor, or spent by a token the choice voids.
type finalAnswer struct {
	by    [32]byte
	spent bool
}

// errEvidence marks a fault where evidence the read was given failed a
// check: a proof that does not verify against the reader's headers at or
// below its tip, a spender that does not spend the outpoint or is not the
// transaction named, an "unspent" as of a block the reader's chain does
// not have. A read that has one is not ErrNotYet: waiting does not mend it.
var errEvidence = errors.New("evidence fails a check")

// NotYetBlocks bounds a wait: a proof or an "unspent" answer at most this
// many blocks away from the reader's header tip is one the next blocks
// can mend (ErrNotYet). Past it, waiting is not the answer: a proof that
// far above the tip is an evidence fault, and an "unspent" that far
// behind is a spend source that does not answer (ErrNoAnswer). Without
// the bound a hostile host or source could keep a reader waiting for
// ever.
const NotYetBlocks = 6

// view is the borgrec.View a read builds: transactions verified against
// the reader's headers, and spend answers from its spend source.
type view struct {
	ctx    context.Context
	r      *Reader
	tip    uint32
	txs    map[[32]byte]mined
	spends map[[borgrec.OriginLen]byte]spendAnswer
	faults []error
}

// admit verifies tx's Merkle path against the reader's headers and keeps
// it. A transaction without a path, or whose path does not verify, or that
// the headers do not hold at its height, is not kept.
func (v *view) admit(tx *transaction.Transaction) ([32]byte, bool) {
	if tx == nil {
		return [32]byte{}, false
	}
	id := borgrec.Txid(tx)
	if _, ok := v.txs[id]; ok {
		return id, true
	}
	mp := tx.MerklePath
	if mp == nil {
		return id, false
	}
	h := chainhash.Hash(id)
	root, err := mp.ComputeRoot(&h)
	if err != nil {
		v.faults = append(v.faults, fmt.Errorf("reader: %s: %w: %v", h, errEvidence, err))
		return id, false
	}
	switch {
	case mp.BlockHeight > v.tip+NotYetBlocks:
		v.faults = append(v.faults, fmt.Errorf("reader: %s: %w: the proof is %d blocks above the header tip", h, errEvidence, mp.BlockHeight-v.tip))
		return id, false
	case mp.BlockHeight > v.tip:
		// mined just above the reader's header tip: its headers catch up
		v.faults = append(v.faults, fmt.Errorf("reader: %s: the proof is above the header tip", h))
		return id, false
	}
	ok, err := v.r.Headers.IsValidRootForHeight(v.ctx, root, mp.BlockHeight)
	switch {
	case err != nil:
		v.faults = append(v.faults, fmt.Errorf("%w: %s: headers: %v", ErrNoAnswer, h, err))
		return id, false
	case !ok:
		v.faults = append(v.faults, fmt.Errorf("reader: %s: %w: the proof does not verify against the headers", h, errEvidence))
		return id, false
	}
	v.txs[id] = mined{tx: tx, height: mp.BlockHeight}
	return id, true
}

// Tx implements borgrec.View. A transaction not yet held is asked of every
// host by txid.
func (v *view) Tx(txid [32]byte) (*transaction.Transaction, uint32, bool) {
	if m, ok := v.txs[txid]; ok {
		return m.tx, m.height, true
	}
	for _, h := range v.r.Hosts {
		txs, err := h.Transactions(v.ctx, [][32]byte{txid})
		if err != nil {
			v.faults = append(v.faults, fmt.Errorf("%w: a host: %w", ErrNoAnswer, err))
			continue
		}
		for _, tx := range txs {
			if borgrec.Txid(tx) == txid {
				if _, ok := v.admit(tx); ok {
					m := v.txs[txid]
					return m.tx, m.height, true
				}
			}
		}
	}
	return nil, 0, false
}

// freshUnspent is spec 7.3's "Fresh": the block an "unspent" is as of is
// on the reader's chain and at most 3 blocks behind its tip.
// A block the reader's chain has under another hash is a fault: the
// source answered on a chain that is not the reader's. An answer more
// than NotYetBlocks past Fresh's bound either way is no wait: behind, the
// source does not answer (ErrNoAnswer); ahead, an evidence fault.
func (v *view) freshUnspent(s Spend) bool {
	switch {
	case s.AsOfHeight > v.tip+NotYetBlocks:
		v.faults = append(v.faults, fmt.Errorf("reader: %w: the spend source answered as of block %d, %d above the header tip", errEvidence, s.AsOfHeight, s.AsOfHeight-v.tip))
		return false
	case s.AsOfHeight+NotYetBlocks < v.tip:
		v.faults = append(v.faults, fmt.Errorf("%w: the spend source answered as of block %d, %d behind the header tip", ErrNoAnswer, s.AsOfHeight, v.tip-s.AsOfHeight))
		return false
	case s.AsOfHeight > v.tip || !borgrec.Fresh(s.AsOfHeight, v.tip):
		return false
	}
	h, err := v.r.Headers.HashAt(v.ctx, s.AsOfHeight)
	switch {
	case err != nil:
		v.faults = append(v.faults, fmt.Errorf("%w: headers at %d: %v", ErrNoAnswer, s.AsOfHeight, err))
		return false
	case h != s.AsOf:
		v.faults = append(v.faults, fmt.Errorf("reader: %w: the spend source's block %d is not the reader's", errEvidence, s.AsOfHeight))
		return false
	}
	return true
}

// Spender implements borgrec.View from the spend source. A spend counts
// only when its transaction is mined and its proof verifies here; an
// "unspent" only when it is fresh. Anything else is no answer.
func (v *view) Spender(o [borgrec.OriginLen]byte) ([32]byte, bool, bool) {
	if a, ok := v.spends[o]; ok {
		return a.by, a.spent, a.answered
	}
	a := v.ask(o)
	v.spends[o] = a
	return a.by, a.spent, a.answered
}

func (v *view) ask(o [borgrec.OriginLen]byte) spendAnswer {
	if by, spent, ok := v.r.Memory.Final(o); ok {
		f := finalAnswer{by: by, spent: spent}
		if f.spent {
			// The spender is needed again to judge it: a final answer
			// saves the spend source, not the bytes.
			if _, _, held := v.Tx(f.by); !held {
				return spendAnswer{}
			}
		}
		return spendAnswer{by: f.by, spent: f.spent, answered: true}
	}
	s, err := v.r.Spends.Spend(v.ctx, o)
	if err != nil {
		v.faults = append(v.faults, fmt.Errorf("%w: %w", ErrNoAnswer, err))
		return spendAnswer{}
	}
	if s.Spent {
		id, ok := v.spender(s, o)
		if !ok {
			// A spend the reader cannot verify is no answer.
			return spendAnswer{}
		}
		return spendAnswer{by: id, spent: true, answered: true}
	}
	if !v.freshUnspent(s) {
		return spendAnswer{pending: s.Pending}
	}
	return spendAnswer{answered: true, pending: s.Pending, asOf: s.AsOfHeight}
}

// spender is the verified spending transaction of a spend answer for the
// outpoint o: the one the source gave, or the one the hosts answer for its
// txid. A transaction that does not spend o is no answer, whatever the
// source says.
func (v *view) spender(s Spend, o [borgrec.OriginLen]byte) ([32]byte, bool) {
	if s.By != nil {
		id, ok := v.admit(s.By)
		if ok && id != s.Txid {
			v.faults = append(v.faults, fmt.Errorf("reader: %w: the spend source named %x and gave %x", errEvidence, s.Txid, id))
		}
		if !ok || id != s.Txid {
			return id, false
		}
	}
	tx, _, ok := v.Tx(s.Txid)
	if !ok {
		return s.Txid, false
	}
	if !spends(tx, o) {
		v.faults = append(v.faults, fmt.Errorf("reader: %w: %x does not spend the outpoint the spend source named it for", errEvidence, s.Txid))
		return s.Txid, false
	}
	return s.Txid, true
}

// unanswered is the error of a read left unverified. It wraps
// ErrUnverified and, by what the view saw: the first evidence fault (a
// check failed: waiting does not mend it); else ErrNoAnswer when the
// headers or the spend source did not answer; else ErrNotYet, the read
// lacks only what a later block or the hosts catching up gives.
func (v *view) unanswered(msg string) error {
	var noAnswer error
	for _, f := range v.faults {
		if errors.Is(f, errEvidence) {
			return fmt.Errorf("%w: %s: %w", ErrUnverified, msg, f)
		}
		if noAnswer == nil && errors.Is(f, ErrNoAnswer) {
			noAnswer = f
		}
	}
	if noAnswer != nil {
		return fmt.Errorf("%w: %s: %w", ErrUnverified, msg, noAnswer)
	}
	return fmt.Errorf("%w: %s: %w", ErrUnverified, msg, ErrNotYet)
}

// spends reports whether tx has an input that spends o.
func spends(tx *transaction.Transaction, o [borgrec.OriginLen]byte) bool {
	for _, in := range tx.Inputs {
		if in.SourceTXID == nil {
			continue
		}
		var t [32]byte
		copy(t[:], in.SourceTXID[:])
		if borgrec.Outpoint(t, in.SourceTxOutIndex) == o {
			return true
		}
	}
	return false
}

// settle keeps the recovery anchor answers of the walk w that are final
// (spec section 8): the anchor of a spine token was seen unspent as of a
// block at least 1,008 above that token's successor, or was spent. Every
// other answer is asked again at the next read.
func (r *Reader) settle(v *view, w *borgrec.Walked) error {
	for i := 0; i+1 < len(w.Spine); i++ {
		o := borgrec.Outpoint(w.Spine[i], borgrec.VoutRecovery)
		a, ok := v.spends[o]
		if !ok || !a.answered {
			continue
		}
		next := v.txs[w.Spine[i+1]]
		final := false
		switch {
		case !a.spent && borgrec.Final(next.height, a.asOf):
			final = true
		case a.spent:
			// A mined spend the walk acted on: by a recovery token the
			// choice voided, or by the one it took, which no later token
			// displaces (borgrec.Settled held the walk until it was deep).
			final = true
		}
		if final {
			if err := r.Memory.SetFinal(o, a.by, a.spent); err != nil {
				return err
			}
		}
	}
	return nil
}

var _ borgrec.View = (*view)(nil)

// Tip implements borgrec.View.
func (v *view) Tip() uint32 { return v.tip }
