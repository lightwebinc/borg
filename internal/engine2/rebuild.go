package engine2

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/state2"
)

// Rebuilder builds old again on its new parents (spec 5.2: a successor
// built on the first txid is rebuilt). parents maps every txid old spends
// that was replaced (a twin adopted, a successor rebuilt) to the
// transaction now in its place, so a root step spending both a step and
// an anchor is rebuilt once, on both. The result is the same record but
// for its prev and base, signed again, with a fresh fee input; it returns
// the transactions its inputs spend too.
type Rebuilder func(ctx context.Context, old state2.Entry, oldTx *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error)

// FeeReleaser is a Funder that can take back a fee input it gave and that
// was never journaled (a rebuild the journal refused).
type FeeReleaser interface {
	ReleaseFee(ctx context.Context, txid chainhash.Hash, vout uint32) error
}

// ErrRebuild is a rebuild that is not the same transition as the
// transaction it replaces.
var ErrRebuild = errors.New("engine2: the rebuild is not the same transition")

// sweep settles every journaled, live entry that spends a replaced or
// orphaned transaction, until none is left: an entry spending an orphan
// is an orphan; one spending what was replaced is rebuilt on what
// replaced it (Rebuild), or an orphan when it cannot be; one that is
// itself replaced already (a crash between journaling its rebuild and
// voiding it) is void. It reads the journal afresh after every change,
// so it never works from a stale view, and it runs on every Resend and
// Confirm, so a cascade a crash cut short is finished.
func (e *Engine) sweep(ctx context.Context) error {
	for {
		changed, err := e.sweepOnce(ctx)
		if err != nil || !changed {
			return err
		}
	}
}

func (e *Engine) sweepOnce(ctx context.Context) (bool, error) {
	all := e.J.List(nil)
	repl := map[string]string{} // replaced txid to the live entry in its place
	dead := map[string]bool{}
	for _, x := range all {
		if x.Replaces != "" && x.Status != state2.Void {
			repl[x.Replaces] = x.Txid
		}
		if x.Status == state2.Void && x.Orphan {
			dead[x.Txid] = true
		}
	}
	for _, x := range all {
		if x.Kind == state2.KindReserve {
			continue
		}
		cur, tx, ok := e.J.Get(x.Txid)
		if !ok || tx == nil || cur.Status == state2.Void || cur.Status == state2.Mined {
			continue
		}
		if nid, ok := repl[cur.Txid]; ok {
			return true, e.J.MarkVoid(cur.Txid, "replaced by "+nid, e.tipOr0(ctx))
		}
		parents := map[chainhash.Hash]*transaction.Transaction{}
		orphan := ""
		for _, in := range tx.Inputs {
			if in.SourceTXID == nil {
				continue
			}
			s := in.SourceTXID.String()
			if dead[s] {
				orphan = s
			}
			if nid, ok := repl[s]; ok {
				_, ntx, ok := e.J.Get(nid)
				if !ok || ntx == nil {
					return false, fmt.Errorf("engine2: journaled %s does not parse", nid)
				}
				parents[*in.SourceTXID] = ntx
			}
		}
		switch {
		case orphan != "":
			return true, e.orphan(ctx, cur, fmt.Errorf("engine2: %s spends %s, which will never be mined: %w", cur.Txid, orphan, ErrRefused))
		case len(parents) > 0:
			return true, e.rebuild(ctx, cur, tx, parents)
		}
	}
	return false, nil
}

// orphan makes ent void for good, with a notice; what spends it follows.
func (e *Engine) orphan(ctx context.Context, ent state2.Entry, err error) error {
	if merr := e.J.MarkOrphan(ent.Txid, err.Error(), e.tipOr0(ctx)); merr != nil {
		return merr
	}
	e.notify(Notice{Txid: ent.Txid, Kind: ent.Kind, Err: err, What: "void"})
	return nil
}

// rebuild builds ent again on parents through Rebuild, checks it is the
// same transition, journals it as ent's replacement and voids ent. The
// journal line links the two, so a crash between them converges (sweep).
func (e *Engine) rebuild(ctx context.Context, ent state2.Entry, tx *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) error {
	if e.Rebuild == nil {
		return e.orphan(ctx, ent, fmt.Errorf("engine2: %s spends a replaced transaction and there is no rebuilder: %w", ent.Txid, ErrRefused))
	}
	ntx, srcs, err := e.Rebuild(ctx, ent, tx, parents)
	if err != nil {
		return e.orphan(ctx, ent, fmt.Errorf("engine2: rebuild of %s: %v: %w", ent.Txid, err, ErrRefused))
	}
	if err := sameTransition(tx, ntx, parents); err != nil {
		e.releaseFee(ctx, ntx)
		return e.orphan(ctx, ent, fmt.Errorf("engine2: rebuild of %s: %w: %w", ent.Txid, err, ErrRefused))
	}
	nid := ntx.TxID().String()
	n := state2.Entry{Kind: ent.Kind, Hall: ent.Hall, Origin: ent.Origin, Issuer: ent.Issuer, Tree: ent.Tree, Vout: ent.Vout,
		Sources: hexes(srcs), Seq: seqOf(ent.Kind, ntx), Replaces: ent.Txid}
	if err := e.J.Add(n, ntx); err != nil {
		e.releaseFee(ctx, ntx)
		return err
	}
	if err := e.J.MarkVoid(ent.Txid, "rebuilt as "+nid, e.tipOr0(ctx)); err != nil {
		return err
	}
	e.notify(Notice{Txid: ent.Txid, Kind: ent.Kind, What: "rebuild", Twin: nid})
	return nil
}

// releaseFee gives a never-journaled transaction's fee input (its last)
// back to the Funder, when it can take it.
func (e *Engine) releaseFee(ctx context.Context, tx *transaction.Transaction) {
	r, ok := e.Funder.(FeeReleaser)
	if !ok || tx == nil || len(tx.Inputs) == 0 {
		return
	}
	in := tx.Inputs[len(tx.Inputs)-1]
	if in.SourceTXID == nil {
		return
	}
	if err := r.ReleaseFee(ctx, *in.SourceTXID, in.SourceTxOutIndex); err != nil {
		e.notify(Notice{Txid: tx.TxID().String(), Err: err, What: "fee"})
	}
}

// sameTransition holds a rebuild to the transaction it replaces: the same
// chain inputs (every input but the fee input, last) on the same outpoints
// but for a replaced parent's txid, mapped through parents; the same
// outputs, byte for byte, but for the token script and the change; and
// in the token, the same record but for prev and base, each the old one
// mapped through parents.
func sameTransition(old, nw *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) error {
	if nw == nil {
		return fmt.Errorf("%w: no transaction", ErrRebuild)
	}
	if len(old.Inputs) != len(nw.Inputs) || len(old.Outputs) != len(nw.Outputs) || len(old.Outputs) == 0 || len(old.Inputs) == 0 {
		return fmt.Errorf("%w: %d inputs and %d outputs, want %d and %d", ErrRebuild, len(nw.Inputs), len(nw.Outputs), len(old.Inputs), len(old.Outputs))
	}
	mapID := func(h [32]byte) [32]byte {
		if p, ok := parents[chainhash.Hash(h)]; ok {
			return borgrec.Txid(p)
		}
		return h
	}
	for i := 0; i < len(old.Inputs)-1; i++ {
		a, b := old.Inputs[i], nw.Inputs[i]
		if a.SourceTXID == nil || b.SourceTXID == nil || mapID([32]byte(*a.SourceTXID)) != [32]byte(*b.SourceTXID) ||
			a.SourceTxOutIndex != b.SourceTxOutIndex || a.SequenceNumber != b.SequenceNumber {
			return fmt.Errorf("%w: input %d", ErrRebuild, i)
		}
	}
	if old.LockTime != nw.LockTime || old.Version != nw.Version {
		return fmt.Errorf("%w: version or lock time", ErrRebuild)
	}
	ot, err := borgrec.ReadTokenScript(*old.Outputs[0].LockingScript)
	if err != nil {
		return fmt.Errorf("%w: the old token: %v", ErrRebuild, err)
	}
	if nw.Outputs[0].LockingScript == nil {
		return fmt.Errorf("%w: no token", ErrRebuild)
	}
	nt, err := borgrec.ReadTokenScript(*nw.Outputs[0].LockingScript)
	if err != nil {
		return fmt.Errorf("%w: the token: %v", ErrRebuild, err)
	}
	if old.Outputs[0].Satoshis != nw.Outputs[0].Satoshis {
		return fmt.Errorf("%w: the token's satoshis", ErrRebuild)
	}
	if nt.Org.Prev != mapID(ot.Org.Prev) || nt.Org.Base != mapID(ot.Org.Base) {
		return fmt.Errorf("%w: prev or base not the new parents", ErrRebuild)
	}
	same := *nt.Org
	same.Prev, same.Base = ot.Org.Prev, ot.Org.Base
	a, err := ot.Org.Encode()
	if err != nil {
		return err
	}
	b, err := same.Encode()
	if err != nil {
		return err
	}
	if !bytes.Equal(a, b) {
		return fmt.Errorf("%w: the record changed", ErrRebuild)
	}
	// the token's own outputs (the anchors of a root token) are the same;
	// what follows is the fee's change, which a fresh fee input moves
	tokenOuts := 1
	if ot.Org.IsRoot() {
		tokenOuts = 2
		if len(ot.Org.Recovery) != 0 {
			tokenOuts = 3
		}
	}
	for i := 1; i < tokenOuts && i < len(old.Outputs); i++ {
		x, y := old.Outputs[i], nw.Outputs[i]
		if x.Satoshis != y.Satoshis || x.LockingScript == nil || y.LockingScript == nil || !bytes.Equal(*x.LockingScript, *y.LockingScript) {
			return fmt.Errorf("%w: output %d", ErrRebuild, i)
		}
	}
	return nil
}
