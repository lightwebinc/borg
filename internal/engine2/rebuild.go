package engine2

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/mint"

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
// dead transaction, until none is left. A replaced transaction's
// replacement is the end of its chain of replacements (S, S', S”), void
// links included; when that end is live, a token spending the replaced
// one is rebuilt on it (Rebuild), and when it is void the replaced one is
// dead. Dead is any void transaction with no live replacement, an orphan
// or one a proven conflict voided: what spends it is an orphan. A carrier
// or tree spending a replaced transaction is an orphan too: only tokens
// are rebuilt. An entry whose own chain ends live is void (a crash came
// between journaling its rebuild and voiding it). It reads the journal
// afresh after every change, and it runs on every Resend and Confirm, so
// a cascade a crash cut short is finished.
//
// A Rebuild that fails for a passing reason (a locked wallet, an empty
// funder, the network) leaves the entry as it is for the next sweep; its
// txid is in the pending set returned, so Resend does not send it, and
// the errors are joined.
func (e *Engine) sweep(ctx context.Context) (map[string]bool, error) {
	pending := map[string]bool{}
	var errs []error
	for {
		changed, err := e.sweepOnce(ctx, pending, &errs)
		if err != nil {
			return pending, err
		}
		if !changed {
			return pending, errors.Join(errs...)
		}
	}
}

// chains is each replaced txid's last replacement, following the links.
func chains(all []state2.Entry) map[string]state2.Entry {
	next := map[string]state2.Entry{}
	for _, x := range all {
		if x.Replaces == "" {
			continue
		}
		// a live link wins over a void one for the same original
		if old, ok := next[x.Replaces]; !ok || old.Status == state2.Void {
			next[x.Replaces] = x
		}
	}
	out := map[string]state2.Entry{}
	for id := range next {
		end, seen := next[id], map[string]bool{id: true}
		for {
			n, ok := next[end.Txid]
			if !ok || seen[end.Txid] {
				break
			}
			seen[end.Txid] = true
			end = n
		}
		out[id] = end
	}
	return out
}

func (e *Engine) sweepOnce(ctx context.Context, pending map[string]bool, errs *[]error) (bool, error) {
	all := e.J.List(nil)
	ends := chains(all)
	void := map[string]bool{}
	for _, x := range all {
		if x.Status == state2.Void && x.Kind != state2.KindReserve {
			void[x.Txid] = true
		}
	}
	// dead: void, with no live end to a replacement chain
	dead := func(id string) bool {
		if end, ok := ends[id]; ok {
			return end.Status == state2.Void
		}
		return void[id]
	}
	for _, x := range all {
		if x.Kind == state2.KindReserve || pending[x.Txid] {
			continue
		}
		cur, tx, ok := e.J.Get(x.Txid)
		if !ok || tx == nil || cur.Status == state2.Void || cur.Status == state2.Mined {
			continue
		}
		if end, ok := ends[cur.Txid]; ok {
			if end.Status != state2.Void {
				return true, e.J.MarkVoid(cur.Txid, "replaced by "+end.Txid, e.tipOr0(ctx))
			}
			return true, e.orphan(ctx, cur, fmt.Errorf("engine2: %s was replaced by %s, which is void: %w", cur.Txid, end.Txid, ErrRefused))
		}
		parents := map[chainhash.Hash]*transaction.Transaction{}
		orphan := ""
		for _, in := range tx.Inputs {
			if in.SourceTXID == nil {
				continue
			}
			s := in.SourceTXID.String()
			if dead(s) {
				orphan = s
				continue
			}
			if end, ok := ends[s]; ok {
				_, ntx, ok := e.J.Get(end.Txid)
				if !ok || ntx == nil {
					return false, fmt.Errorf("engine2: journaled %s does not parse", end.Txid)
				}
				parents[*in.SourceTXID] = ntx
			}
		}
		switch {
		case orphan != "":
			return true, e.orphan(ctx, cur, fmt.Errorf("engine2: %s spends %s, which will never be mined: %w", cur.Txid, orphan, ErrRefused))
		case len(parents) > 0 && cur.Kind != state2.KindToken:
			return true, e.orphan(ctx, cur, fmt.Errorf("engine2: %s %s spends a replaced transaction, and only tokens are rebuilt: %w", cur.Kind, cur.Txid, ErrRefused))
		case len(parents) > 0:
			err := e.rebuild(ctx, cur, tx, parents)
			if errors.Is(err, errPassing) {
				pending[cur.Txid] = true
				*errs = append(*errs, err)
				return true, nil
			}
			return true, err
		}
	}
	return false, nil
}

// journalAdd is J.Add; a test stands in a failure the journal cannot be
// made to give (an fsync error).
var journalAdd = func(j *state2.Journal, n state2.Entry, tx *transaction.Transaction) error { return j.Add(n, tx) }

// errPassing marks a Rebuild failure to try again.
var errPassing = errors.New("engine2: rebuild failed for now")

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
// A Rebuild error is final (an orphan) only when it wraps ErrRebuild or
// ErrRefused; any other is errPassing.
func (e *Engine) rebuild(ctx context.Context, ent state2.Entry, tx *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) error {
	if e.Rebuild == nil {
		return e.orphan(ctx, ent, fmt.Errorf("engine2: %s spends a replaced transaction and there is no rebuilder: %w", ent.Txid, ErrRefused))
	}
	ntx, srcs, err := e.Rebuild(ctx, ent, tx, parents)
	if err != nil {
		if errors.Is(err, ErrRebuild) || errors.Is(err, ErrRefused) {
			return e.orphan(ctx, ent, fmt.Errorf("engine2: rebuild of %s: %w: %w", ent.Txid, err, ErrRefused))
		}
		return fmt.Errorf("%w: %s: %w", errPassing, ent.Txid, err)
	}
	if err := sameTransition(tx, ntx, parents, e.Fees); err != nil {
		e.releaseFee(ctx, ntx)
		return e.orphan(ctx, ent, fmt.Errorf("engine2: rebuild of %s: %w: %w", ent.Txid, err, ErrRefused))
	}
	nid := ntx.TxID().String()
	n := state2.Entry{Kind: ent.Kind, Hall: ent.Hall, Origin: ent.Origin, Issuer: ent.Issuer, Tree: ent.Tree, Vout: ent.Vout,
		Sources: hexes(srcs), Seq: seqOf(ent.Kind, ntx), Replaces: ent.Txid}
	if err := journalAdd(e.J, n, ntx); err != nil {
		// only a line never written gives the fee back: after a failed
		// fsync the line may be on disk, and the rebuild with it
		if errors.Is(err, state2.ErrNotWritten) {
			e.releaseFee(ctx, ntx)
		}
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
// outputs, byte for byte, but for the token script, with at most one
// output after them (the change, there or not: a fresh fee input moves
// it); in the token, the same record but for prev and base, each the old
// one mapped through parents; and a fee no more than fees ask for its
// size, plus the dust a dropped change adds, so the change cannot be
// turned into fee.
func sameTransition(old, nw *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction, fees mint.Fees) error {
	if nw == nil {
		return fmt.Errorf("%w: no transaction", ErrRebuild)
	}
	if len(old.Inputs) != len(nw.Inputs) || len(old.Outputs) == 0 || len(nw.Outputs) == 0 || len(old.Inputs) == 0 {
		return fmt.Errorf("%w: %d inputs and %d outputs, want %d inputs", ErrRebuild, len(nw.Inputs), len(nw.Outputs), len(old.Inputs))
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
	if len(nw.Outputs) < tokenOuts || len(nw.Outputs) > tokenOuts+1 || len(old.Outputs) < tokenOuts {
		return fmt.Errorf("%w: %d outputs, want %d and change", ErrRebuild, len(nw.Outputs), tokenOuts)
	}
	for i := 1; i < tokenOuts; i++ {
		x, y := old.Outputs[i], nw.Outputs[i]
		if x.Satoshis != y.Satoshis || x.LockingScript == nil || y.LockingScript == nil || !bytes.Equal(*x.LockingScript, *y.LockingScript) {
			return fmt.Errorf("%w: output %d", ErrRebuild, i)
		}
	}
	return feeCapped(nw, fees)
}

// feeCapped holds tx's fee to what fees ask for its size, plus the dust
// (or floor) a dropped change adds. Every input must carry its source.
func feeCapped(tx *transaction.Transaction, fees mint.Fees) error {
	var in, out uint64
	for i, x := range tx.Inputs {
		o := x.SourceTxOutput()
		if o == nil {
			return fmt.Errorf("%w: input %d has no source to price the fee", ErrRebuild, i)
		}
		in += o.Satoshis
	}
	for _, o := range tx.Outputs {
		out += o.Satoshis
	}
	if out > in {
		return fmt.Errorf("%w: outputs exceed inputs", ErrRebuild)
	}
	want, err := fees.For(tx.Size())
	if err != nil {
		return err
	}
	slack := fees.Dust
	if slack < fees.Floor {
		slack = fees.Floor
	}
	if in-out > want+slack {
		return fmt.Errorf("%w: fee %d, at most %d", ErrRebuild, in-out, want+slack)
	}
	return nil
}
