package borgrec

import (
	"github.com/bsv-blockchain/go-sdk/transaction"
)

// Chain statuses a reader and an index report.
const (
	StatusLive       = "live"
	StatusHalted     = "halted"
	StatusUnverified = "unverified"
	StatusVoided     = "voided"
	StatusUnresolved = "unresolved"
	StatusMismatch   = "mismatch"
)

// View is what a walk reads: mined transactions by txid with the height of
// their block, and, for an outpoint, the mined transaction that spends it.
// A reader builds one from a host's answers checked against its own headers
// and from its spend source; an index from what it has admitted. answered
// is false when the view has no positive answer for the outpoint (neither
// "spent by this" nor "unspent").
type View interface {
	Tx(txid [32]byte) (tx *transaction.Transaction, height uint32, ok bool)
	Spender(outpoint [OriginLen]byte) (txid [32]byte, spent, answered bool)
	// Tip is the height of the view's header tip.
	Tip() uint32
}

// Walked is the canonical path of an organization: the spine of root
// tokens, then the steps from the latest root token to the tip.
type Walked struct {
	// Spine is the root tokens from seq 0 to the latest, by txid.
	Spine [][32]byte
	// Steps are the well-formed steps after the latest root token, in
	// order; the tip is the last of them, or the latest root token.
	Steps [][32]byte
	// Tip is the txid of the tip and TipOrg its record.
	Tip    [32]byte
	TipOrg *Org
	// Status is live, halted or unverified.
	Status string
	// RootHeight is the height of the latest root token: a verdict that
	// rests on this walk is as final as that token is old.
	RootHeight uint32
}

// Root is the latest root token's txid.
func (w *Walked) Root() [32]byte { return w.Spine[len(w.Spine)-1] }

// reaches reports whether the token at txid is root, or follows it through
// well-formed steps only, each spending its parent's token output. held is
// false when the view lacks a transaction the answer needs.
func reaches(v View, txid, root [32]byte) (reached, held bool) {
	for i := 0; i < MaxSafe; i++ {
		if txid == root {
			return true, true
		}
		tx, _, ok := v.Tx(txid)
		if !ok {
			return false, false
		}
		t, err := ReadToken(tx)
		if err != nil || t.Org.IsRoot() {
			return false, true
		}
		parentTx, _, ok := v.Tx(t.Org.Prev)
		if !ok {
			return false, false
		}
		if _, err := CheckStepTx(parentTx, tx); err != nil {
			return false, true
		}
		txid = t.Org.Prev
	}
	return false, true
}

// Walk follows an organization from the transaction of its seq 0 token to
// its canonical tip: along the spine by the anchor spends and the recovery
// choice, then from the latest root token through well-formed steps. It
// never takes a highest seq from anyone: each move is a spend the view
// answers and a transaction Walk judges itself.
//
// The status is unverified when the view has no positive answer where the
// walk needs one, when a recovery token that could win is not yet deep
// enough to act on, or when the first transaction is not a seq 0 token.
func Walk(v View, first [32]byte) *Walked {
	w := &Walked{Status: StatusUnverified}
	tx, height, ok := v.Tx(first)
	if !ok {
		return w
	}
	if _, err := CheckFirstTx(tx); err != nil {
		return w
	}
	for {
		p := Txid(tx)
		pTok, _ := ReadToken(tx)
		w.Spine = append(w.Spine, p)
		w.RootHeight = height

		// N: the root's token that spends P's ordinary anchor.
		var nTx *transaction.Transaction
		var nHeight uint32
		nID, spent, answered := v.Spender(Outpoint(p, VoutAnchor))
		if !answered {
			return w
		}
		if spent {
			// A spend the view names and cannot show is no answer: the
			// spender may be the root token that moves the spine.
			cand, h, ok := v.Tx(nID)
			if !ok {
				return w
			}
			if t, err := ReadToken(cand); err == nil && t.Org.IsRoot() && !t.Org.IsRecovery() {
				// Without every transaction from its parent back to P there
				// is no telling whether it is on the spine.
				reached, held := reaches(v, t.Org.Prev, p)
				if !held {
					return w
				}
				if parentTx, _, ok := v.Tx(t.Org.Prev); reached && ok {
					if _, _, err := CheckRootTx(parentTx, tx, cand); err == nil {
						nTx, nHeight = cand, h
					}
				}
			}
		}
		// X: the recovery token that spends P's recovery anchor.
		var xTx *transaction.Transaction
		var xHeight uint32
		if len(pTok.Org.Recovery) != 0 {
			xID, spent, answered := v.Spender(Outpoint(p, VoutRecovery))
			if !answered {
				return w
			}
			if spent {
				cand, h, ok := v.Tx(xID)
				if !ok {
					return w
				}
				if _, err := CheckRecoveryTx(tx, cand); err == nil {
					xTx, xHeight = cand, h
				}
			}
		}
		if xTx != nil && !Settled(nTx != nil, nHeight, xHeight, v.Tip()) {
			return w
		}
		switch Choose(nTx != nil, nHeight, xTx != nil, xHeight) {
		case WinRoot:
			tx, height = nTx, nHeight
			continue
		case WinRecovery:
			tx, height = xTx, xHeight
			continue
		}
		break
	}

	// From the latest root token through well-formed steps to the tip.
	for {
		id := Txid(tx)
		t, _ := ReadToken(tx)
		w.Tip, w.TipOrg = id, t.Org
		next, spent, answered := v.Spender(Outpoint(id, VoutToken))
		if !answered {
			w.Status = StatusUnverified
			return w
		}
		if !spent {
			w.Status = StatusLive
			return w
		}
		cand, _, ok := v.Tx(next)
		if !ok {
			w.Status = StatusUnverified
			return w
		}
		if _, err := CheckStepTx(tx, cand); err != nil {
			// Spent by something that is not a well-formed step. A root
			// step of the root's own would have moved the spine above, so
			// whatever this is, the chain is halted here.
			w.Status = StatusHalted
			return w
		}
		w.Steps = append(w.Steps, next)
		tx = cand
	}
}

// Descends reports whether a reader that held the walk `held` accepts the
// walk `next`: the held tip's root token, or an ancestor of it on the held
// spine, is on the new spine. A step forward, a resume and a recovery are
// each accepted; an answer from another chain is not.
func Descends(held, next *Walked) bool {
	if next.Status == StatusUnverified || len(held.Spine) == 0 {
		return next.Status != StatusUnverified
	}
	on := map[[32]byte]bool{}
	for _, id := range next.Spine {
		on[id] = true
	}
	for i := len(held.Spine) - 1; i >= 0; i-- {
		if on[held.Spine[i]] {
			return true
		}
	}
	return false
}

// Sets is the state of an organization's four sets after one token. A set
// whose Resolved is false is unresolved: a root token declared a root and
// count its lists do not produce from its base, and nothing since has
// mended it. A reader fails closed for that set.
type Sets struct {
	State    [4]State
	Resolved [4]bool
}

// Folder computes the state after any token of a chain a view holds, void
// tokens included, because a resume or a recovery may name one as its base.
type Folder struct {
	v    View
	memo map[[32]byte]*Sets
}

// NewFolder folds over the view v.
func NewFolder(v View) *Folder { return &Folder{v: v, memo: map[[32]byte]*Sets{}} }

// After is the state after the token at txid, or ok false when the view
// does not hold the token or one it depends on, or when a base on the way
// names a token of another organization: there is then no state to fold
// onto, and a reader fails closed.
//
//   - At seq 0 each set is its add list.
//   - After a step, each set is the parent's, folded with the step's lists
//     when they reproduce the step's count and root, and unchanged otherwise.
//   - After a root token, each set is the state after its base, folded with
//     its lists, when that gives the root and count it declares; otherwise
//     the set is unresolved.
func (f *Folder) After(txid [32]byte) (*Sets, bool) {
	// Collect the tokens to fold, oldest dependency last, without recursion.
	var stack [][32]byte
	var of *Org
	next := txid
	for {
		if _, done := f.memo[next]; done {
			break
		}
		tx, _, ok := f.v.Tx(next)
		if !ok {
			return nil, false
		}
		t, err := ReadToken(tx)
		if err != nil {
			return nil, false
		}
		if of == nil {
			of = t.Org
		}
		if t.Org.Hall != of.Hall || t.Org.Origin != of.Origin {
			return nil, false
		}
		stack = append(stack, next)
		if t.Org.Seq == 0 {
			break
		}
		next = t.Org.Base
	}
	for i := len(stack) - 1; i >= 0; i-- {
		tx, _, _ := f.v.Tx(stack[i])
		t, _ := ReadToken(tx)
		out := &Sets{}
		base := f.memo[t.Org.Base]
		for k := SetRoll; k <= SetIndex; k++ {
			switch {
			case t.Org.Seq == 0:
				st := StateOf(t.Org.Sets[k].Add)
				out.State[k], out.Resolved[k] = st, st.Matches(&t.Org.Sets[k])
			case !base.Resolved[k]:
				// Nothing folds from an unresolved set.
			case t.Org.IsRoot():
				out.State[k], out.Resolved[k] = Resolve(base.State[k], &t.Org.Sets[k])
			default:
				out.State[k], _ = Fold(base.State[k], &t.Org.Sets[k])
				out.Resolved[k] = true
			}
		}
		f.memo[stack[i]] = out
	}
	return f.memo[txid], true
}
