package engine2

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/state2"
)

// Net sends what the engine builds and answers what the chain holds.
//
//   - Broadcast gives a mineable transaction (a tree, a token) to the
//     network.
//   - Submit gives a token or a carrier, with what it spends, to the hall's
//     hosts.
//   - Status says whether the network has a transaction, and whether and
//     where it is mined.
//   - SpentBy says which transaction spends an outpoint, if any.
//   - Transaction gives a transaction the network holds, by txid (to
//     compare a spender with ours).
//
// The contract on errors: an error wraps ErrRefused only when the refusal
// depends on the submitted bytes alone (a bad script, a broken record, a
// conflicting spend), so sending the same bytes again cannot help. A
// refusal that depends on the receiver's state (a parent it has not seen
// yet, a missing input, a host behind, a fee policy) is never ErrRefused:
// it is passing, and the entry stays to be sent again.
//
// The engine trusts the chain over either: a refused broadcast voids an
// entry only once one of its inputs is shown spent by another transaction,
// and a later Status that finds it undoes the void.
type Net interface {
	Broadcast(ctx context.Context, tx *transaction.Transaction) error
	Submit(ctx context.Context, hall string, tx *transaction.Transaction, sources ...*transaction.Transaction) error
	Status(ctx context.Context, txid chainhash.Hash) (TxStatus, error)
	SpentBy(ctx context.Context, txid chainhash.Hash, vout uint32) (by chainhash.Hash, spent bool, err error)
	Transaction(ctx context.Context, txid chainhash.Hash) (*transaction.Transaction, error)
}

// TxStatus is what the network knows of a transaction.
type TxStatus struct {
	Known  bool   // in the mempool or a block
	Mined  bool   // in a block
	Height uint32 // the block's height, when mined
}

// ErrRefused marks a final refusal from Net: see Net.
var ErrRefused = errors.New("engine2: refused for good")

// ErrPending is a carrier held back because its funding tree is not yet
// sent: the hosts would refuse it for a parent they have not seen.
var ErrPending = errors.New("engine2: waiting for the funding tree")

// ErrUnmined is a token broadcast and held back from the hosts until it
// mines: a host admits a token only with its own proof (docs/host.md, the
// token BEEF carries every transaction proven), and refuses it unproven as
// beef. Confirm sends it once it is mined.
var ErrUnmined = errors.New("engine2: the hosts take a token once it mines")

// ErrUnsent is a journaled transaction no broadcaster took this time, for
// a passing reason (a node that has not seen its parent yet, a busy or
// unreachable node): it stays in the journal and the next confirm sends
// it again.
var ErrUnsent = errors.New("engine2: not yet taken by the network")

// Notice is something the engine did on its own that its caller should
// see: an entry made void, a void undone, a rebroadcast, or a transaction
// the network took and the hosts refused (Hosts).
type Notice struct {
	Txid  string
	Kind  string
	Err   error
	Hosts bool
	What  string // "void", "unvoid", "rebroadcast", "hosts", "adopt", "rebuild"
	Twin  string // for "adopt": the txid adopted in Txid's place; for "rebuild": the rebuilt txid
}

// Engine builds, journals and sends.
type Engine struct {
	Builder
	J   *state2.Journal
	Net Net
	// TreeSize is the outputs of a carrier funding tree; 0 is 48.
	TreeSize int
	// Notify, when set, hears what the engine did on its own.
	Notify func(Notice)
	// Tip is the chain tip (the header source's), for the confirmation
	// pass; nil leaves rebroadcast off.
	Tip func(context.Context) (uint32, error)
	// RebroadcastAfter is the blocks an unmined broadcast waits before it
	// is sent again; 0 is 6.
	RebroadcastAfter uint32
	// Rebuild, when set, rebuilds a journaled successor of an adopted
	// twin's original on the twin; nil (or its failure) voids the
	// successor instead, with a notice.
	Rebuild Rebuilder
	// Carrier, when set, gives a carrier of [hall, origin] by txid with
	// its funding tree as its input's SourceTransaction: a group record
	// past gseq 0 goes to the hosts with its predecessor and that one's
	// tree, and a predecessor this journal did not build comes from it.
	Carrier func(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, txid [32]byte) (*transaction.Transaction, error)

	mu sync.Mutex // one tree choice at a time

	smu     sync.Mutex
	shallow map[string]bool // voids the last Confirm found proven, not yet FinalDepth deep
}

// ErrNoNet is a send with no Net.
var ErrNoNet = errors.New("engine2: no network")

func originHex(o [borgrec.OriginLen]byte) string { return hex.EncodeToString(o[:]) }

func hexes(txs []*transaction.Transaction) []string {
	out := make([]string, len(txs))
	for i, t := range txs {
		out[i] = hex.EncodeToString(t.Bytes())
	}
	return out
}

// send journals tx as built, with its sources, then sends it, then marks
// it sent. A crash between the two leaves it built: Resend sends the same
// bytes, with the same sources, again. A final refusal marks it void.
func (e *Engine) send(ctx context.Context, ent state2.Entry, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	if e.Net == nil {
		return ErrNoNet
	}
	ent.Sources = hexes(sources)
	ent.Seq = seqOf(ent.Kind, tx)
	if err := e.J.Add(ent, tx); err != nil {
		return err
	}
	return e.settle(ctx, ent, tx, sources...)
}

// seqOf is a token's record sequence number (0 for anything else).
func seqOf(kind string, tx *transaction.Transaction) uint64 {
	if kind != state2.KindToken || len(tx.Outputs) == 0 || tx.Outputs[0].LockingScript == nil {
		return 0
	}
	t, err := borgrec.ReadTokenScript(*tx.Outputs[0].LockingScript)
	if err != nil {
		return 0
	}
	return t.Org.Seq
}

// settle delivers one entry and records the outcome. A mineable entry is
// broadcast unless the journal says the network already took it; then it
// goes to the hosts. A refused broadcast is resolved against the chain
// (resolve): a twin is adopted, a proven conflict voids it, anything else
// stays to be sent. A host refusal of a broadcast transaction is noticed,
// and the entry is marked sent: it is on the chain whatever the hosts say.
// A carrier is never broadcast; it waits while its tree is unsent, is void
// when its tree is, and the hosts' refusal of its own bytes voids it.
func (e *Engine) settle(ctx context.Context, ent state2.Entry, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	id := tx.TxID().String()
	if ent.Kind == state2.KindCarrier && ent.Tree != "" {
		t, _, ok := e.J.Get(ent.Tree)
		if ok && t.Status == state2.Void {
			return e.voidCarrier(ctx, ent, id)
		}
		if ok && t.Status != state2.Sent && t.Status != state2.Mined {
			return fmt.Errorf("engine2: carrier %s: %w", id, ErrPending)
		}
		// the hosts admit a carrier with its funding tree proven (the
		// carrier shape: the carrier and its tree, nothing else), so it
		// waits for the tree's block
		if ok && t.Status != state2.Mined {
			th, err := chainhash.NewHashFromHex(ent.Tree)
			if err != nil {
				return err
			}
			st, err := e.Net.Status(ctx, *th)
			if err != nil || !st.Mined {
				return fmt.Errorf("engine2: carrier %s: tree %s not yet mined: %w", id, ent.Tree, ErrPending)
			}
			if err := e.J.Mark(ent.Tree, state2.Mined, st.Height); err != nil {
				return err
			}
		}
	}
	if ent.Kind != state2.KindCarrier && ent.Status != state2.Broadcast && ent.Status != state2.Mined {
		if err := e.Net.Broadcast(ctx, tx); err != nil {
			err = fmt.Errorf("engine2: broadcast %s: %w", id, err)
			if !errors.Is(err, ErrRefused) {
				// a passing answer ("missing inputs", a mempool conflict)
				// is also what a double-spent input looks like: an input
				// spent by another transaction settles it (twin or void);
				// an input not seen yet keeps it, to be sent again
				by, conflict, cerr := e.conflicted(ctx, tx)
				if cerr == nil && conflict {
					return e.resolve(ctx, ent, tx, fmt.Errorf("%w: %w: input spent by %s", ErrRefused, err, by))
				}
				return e.unsent(ctx, ent, id, err)
			}
			st, serr := e.Net.Status(ctx, *tx.TxID())
			if serr != nil {
				return errors.Join(err, fmt.Errorf("engine2: status of %s: %w", id, serr))
			}
			if !st.Known {
				return e.resolve(ctx, ent, tx, err)
			}
		}
		if err := e.markBroadcast(ctx, id, state2.Broadcast); err != nil {
			return err
		}
	}
	if ent.Hall != "" && ent.Kind == state2.KindToken && ent.Status != state2.Mined {
		// a token goes to the hosts with its own proof, so not before its
		// block: sent unproven, every host refuses it as beef
		st, err := e.Net.Status(ctx, *tx.TxID())
		if err != nil {
			return fmt.Errorf("engine2: token %s: %w: %w", id, ErrUnmined, err)
		}
		if !st.Mined {
			return fmt.Errorf("engine2: token %s: %w", id, ErrUnmined)
		}
	}
	if ent.Hall != "" {
		if err := e.Net.Submit(ctx, ent.Hall, tx, sources...); err != nil {
			err = fmt.Errorf("engine2: submit %s: %w", id, err)
			if !errors.Is(err, ErrRefused) {
				return err
			}
			if ent.Kind == state2.KindCarrier {
				return e.void(ctx, ent, id, err)
			}
			if merr := e.hosted(id, ent.Status, err.Error()); merr != nil {
				return merr
			}
			e.notify(Notice{Txid: id, Kind: ent.Kind, Err: err, Hosts: true, What: "hosts"})
			return nil
		}
	}
	return e.hosted(id, ent.Status, "")
}

// unsent answers a built entry no node took this time, for a passing
// reason. The first such answer starts its clock at the tip; once no node
// has taken it for RebroadcastAfter blocks (the clock Confirm gives a
// dropped broadcast) it is void, with a notice: an input that never
// arrives (a fee coin the wallet never sent on) or a spend no node will
// name would otherwise keep it, and every entry behind it, waiting for
// ever. What spends it is void after it (sweep), a carrier's reservation
// is given back with the carrier, and a fee coin it spent is free again.
func (e *Engine) unsent(ctx context.Context, ent state2.Entry, id string, cause error) error {
	err := fmt.Errorf("%w: %w", ErrUnsent, cause)
	tip, ok := e.tip(ctx)
	// send passes the entry as given, before the journal set it built
	if !ok || (ent.Status != state2.Built && ent.Status != "") {
		return err
	}
	if ent.At == 0 {
		if merr := e.J.MarkAt(id, state2.Built, tip); merr != nil {
			return merr
		}
		return err
	}
	if tip < ent.At+e.after() {
		return err
	}
	return e.void(ctx, ent, id, fmt.Errorf("%w: no node took it in %d blocks: %w", ErrRefused, tip-ent.At, cause))
}

// after is RebroadcastAfter, 6 when unset.
func (e *Engine) after() uint32 {
	if e.RebroadcastAfter == 0 {
		return 6
	}
	return e.RebroadcastAfter
}

// hosted records that the hosts took id (or refused it for good, note): a
// mined entry stays mined, anything else is sent.
func (e *Engine) hosted(id, status, note string) error {
	if status == state2.Mined {
		return e.J.MarkHosted(id, note)
	}
	return e.J.MarkNote(id, state2.Sent, 0, note)
}

// markBroadcast records status with the tip as the start of the
// rebroadcast clock; with no tip it records the status alone, and the
// confirmation pass starts the clock once a tip is known.
func (e *Engine) markBroadcast(ctx context.Context, id, status string) error {
	if h, ok := e.tip(ctx); ok {
		return e.J.MarkAt(id, status, h)
	}
	return e.J.Mark(id, status, 0)
}

// ErrNotDead is a refused transaction the chain gives no proof against:
// nothing else spends its inputs. It stays to be sent again.
var ErrNotDead = errors.New("engine2: refused, and no spend of its inputs proves it dead")

// resolve settles a transaction the network does not hold, against the
// chain. When one of its inputs is spent by another transaction whose
// inputs and outputs are its own byte for byte (a twin: the same token
// with its unlocking scripts encoded another way, spec 5.2), the twin is
// adopted as the entry: it is the same token. Another spender proves it
// dead, and it is void. No spender: it stays (cause, with ErrNotDead).
func (e *Engine) resolve(ctx context.Context, ent state2.Entry, tx *transaction.Transaction, cause error) error {
	id := tx.TxID().String()
	by, conflict, err := e.conflicted(ctx, tx)
	if err != nil {
		return errors.Join(cause, err)
	}
	if !conflict {
		return errors.Join(cause, ErrNotDead)
	}
	twin, err := e.Net.Transaction(ctx, by)
	if err != nil {
		return errors.Join(cause, fmt.Errorf("engine2: spender %s: %w", by, err))
	}
	if twin != nil && *twin.TxID() == by && sameEffects(tx, twin) {
		return e.adopt(ctx, ent, id, twin)
	}
	return e.void(ctx, ent, id, fmt.Errorf("%w: spent by %s", cause, by))
}

// sameEffects reports two transactions that spend the same outpoints in
// the same order and create the same outputs, byte for byte, with the
// same lock time: only their unlocking scripts may differ.
func sameEffects(a, b *transaction.Transaction) bool {
	if len(a.Inputs) != len(b.Inputs) || len(a.Outputs) != len(b.Outputs) || a.LockTime != b.LockTime || a.Version != b.Version {
		return false
	}
	for i, in := range a.Inputs {
		o := b.Inputs[i]
		if in.SourceTXID == nil || o.SourceTXID == nil || *in.SourceTXID != *o.SourceTXID ||
			in.SourceTxOutIndex != o.SourceTxOutIndex || in.SequenceNumber != o.SequenceNumber {
			return false
		}
	}
	for i, out := range a.Outputs {
		o := b.Outputs[i]
		if out.Satoshis != o.Satoshis || out.LockingScript == nil || o.LockingScript == nil ||
			!bytes.Equal(*out.LockingScript, *o.LockingScript) {
			return false
		}
	}
	return true
}

// adopt journals twin in place of the entry id: the same kind, chain and
// sources, at the status the network gives it; id is made void, naming
// the twin.
func (e *Engine) adopt(ctx context.Context, ent state2.Entry, id string, twin *transaction.Transaction) error {
	st, err := e.Net.Status(ctx, *twin.TxID())
	if err != nil {
		return fmt.Errorf("engine2: status of twin %s: %w", twin.TxID(), err)
	}
	n := state2.Entry{Kind: ent.Kind, Hall: ent.Hall, Origin: ent.Origin, Issuer: ent.Issuer, Tree: ent.Tree, Vout: ent.Vout, Sources: ent.Sources, Seq: ent.Seq, Replaces: id, Status: state2.Broadcast}
	if st.Mined {
		n.Status, n.Height = state2.Mined, st.Height
	}
	if err := e.J.Add(n, twin); err != nil {
		return err
	}
	tid := twin.TxID().String()
	if err := e.J.MarkVoid(id, "twin "+tid+" adopted", e.tipOr0(ctx)); err != nil {
		return err
	}
	e.notify(Notice{Txid: id, Kind: ent.Kind, What: "adopt", Twin: tid})
	// a rebuild that fails for now is the next sweep's
	if _, err := e.sweep(ctx); err != nil && !errors.Is(err, errPassing) {
		return err
	}
	if n.Hall == "" {
		return nil
	}
	// the twin goes to the hosts, mined or not
	srcs, err := sourcesOf(ent)
	if err != nil {
		return err
	}
	n.Txid = tid
	return e.settle(ctx, n, twin, srcs...)
}

// sourcesOf is an entry's journaled sources.
func sourcesOf(ent state2.Entry) ([]*transaction.Transaction, error) {
	srcs := make([]*transaction.Transaction, 0, len(ent.Sources))
	for _, h := range ent.Sources {
		s, err := transaction.NewTransactionFromHex(h)
		if err != nil {
			return nil, fmt.Errorf("engine2: a source of %s does not parse: %w", ent.Txid, err)
		}
		srcs = append(srcs, s)
	}
	return srcs, nil
}

// conflicted reports a spender of one of tx's inputs other than tx: the
// one proof that tx can never be mined, or the twin to adopt.
func (e *Engine) conflicted(ctx context.Context, tx *transaction.Transaction) (chainhash.Hash, bool, error) {
	self := *tx.TxID()
	for _, in := range tx.Inputs {
		if in.SourceTXID == nil {
			continue
		}
		by, spent, err := e.Net.SpentBy(ctx, *in.SourceTXID, in.SourceTxOutIndex)
		if err != nil {
			return chainhash.Hash{}, false, fmt.Errorf("engine2: spender of %s:%d: %w", in.SourceTXID, in.SourceTxOutIndex, err)
		}
		if spent && by != self {
			return by, true, nil
		}
	}
	return chainhash.Hash{}, false, nil
}

// tip is the chain tip from the engine's Tip source; false when there is
// none or it failed.
func (e *Engine) tip(ctx context.Context) (uint32, bool) {
	if e.Tip == nil {
		return 0, false
	}
	h, err := e.Tip(ctx)
	if err != nil || h == 0 {
		return 0, false
	}
	return h, true
}

func (e *Engine) tipOr0(ctx context.Context) uint32 {
	h, _ := e.tip(ctx)
	return h
}

func (e *Engine) notify(n Notice) {
	if e.Notify != nil {
		e.Notify(n)
	}
}

func (e *Engine) void(ctx context.Context, ent state2.Entry, id string, err error) error {
	if merr := e.J.MarkVoid(id, err.Error(), e.tipOr0(ctx)); merr != nil {
		return merr
	}
	e.notify(Notice{Txid: id, Kind: ent.Kind, Err: err, What: "void"})
	return err
}

// ErrTreeVoid is a carrier whose funding tree is void: it can never count.
var ErrTreeVoid = errors.New("engine2: the carrier's funding tree is void")

// voidCarrier voids a carrier whose tree is void and gives back its
// reservation.
func (e *Engine) voidCarrier(ctx context.Context, ent state2.Entry, id string) error {
	err := fmt.Errorf("engine2: carrier %s: %w", id, ErrTreeVoid)
	if ent.Vout != nil {
		rid := state2.ReserveID(ent.Tree, *ent.Vout)
		if r, _, ok := e.J.Get(rid); ok && r.Status != state2.Void {
			if merr := e.J.MarkVoid(rid, "tree void", e.tipOr0(ctx)); merr != nil {
				return merr
			}
		}
	}
	return e.void(ctx, ent, id, err)
}

// Confirm is the confirmation pass: for every tree and token the network
// took and the journal does not yet hold mined (void ones too, until the
// void is state2.VoidAge blocks old), it asks the chain. Mined: marked
// mined, with its height (a void is undone). Known and not mined: a void
// is undone (back to broadcast). Unknown, and broadcast at least
// RebroadcastAfter blocks ago (a mempool eviction): resolved against the
// chain first (a twin adopted, a proven conflict void), else sent again.
// Void and unknown: made final once the chain proves it dead (finalize).
// With no tip it neither rebroadcasts nor starts a clock. It returns how
// many it marked mined.
func (e *Engine) Confirm(ctx context.Context) (int, error) {
	if e.Net == nil {
		return 0, ErrNoNet
	}
	tip, haveTip := e.tip(ctx)
	after := e.after()
	mined := 0
	var errs []error
	pending, err := e.sweep(ctx)
	if err != nil && !errors.Is(err, errPassing) {
		return 0, err
	}
	if err != nil {
		errs = append(errs, err)
	}
	ends := chains(e.J.List(nil))
	e.smu.Lock()
	e.shallow = map[string]bool{}
	e.smu.Unlock()
	for _, ent := range e.J.Unconfirmed(tip) {
		if pending[ent.Txid] {
			continue
		}
		_, tx, ok := e.J.Get(ent.Txid)
		if !ok || tx == nil {
			continue
		}
		st, err := e.Net.Status(ctx, *tx.TxID())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		switch {
		case st.Mined:
			if err := e.J.Mark(ent.Txid, state2.Mined, st.Height); err != nil {
				return mined, err
			}
			mined++
			if ent.Status == state2.Void {
				e.notify(Notice{Txid: ent.Txid, Kind: ent.Kind, What: "unvoid"})
			}
		case st.Known:
			if ent.Status == state2.Void {
				if err := e.markBroadcast(ctx, ent.Txid, state2.Broadcast); err != nil {
					return mined, err
				}
				e.notify(Notice{Txid: ent.Txid, Kind: ent.Kind, What: "unvoid"})
			} else if ent.At == 0 && haveTip {
				// broadcast with no tip known then: the clock starts now
				if err := e.J.MarkAt(ent.Txid, ent.Status, tip); err != nil {
					return mined, err
				}
			}
		case ent.Status == state2.Void:
			if err := e.finalize(ctx, ent, tx, ends, tip, haveTip); err != nil {
				return mined, err
			}
		case !haveTip:
		case ent.At == 0:
			// broadcast with no tip known then: the clock starts now
			if err := e.J.MarkAt(ent.Txid, ent.Status, tip); err != nil {
				return mined, err
			}
		case tip >= ent.At+after:
			by, conflict, err := e.conflicted(ctx, tx)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if conflict {
				if err := e.resolve(ctx, ent, tx, fmt.Errorf("engine2: dropped, input spent by %s: %w", by, ErrRefused)); err != nil {
					errs = append(errs, err)
				}
				continue
			}
			if err := e.Net.Broadcast(ctx, tx); err != nil {
				errs = append(errs, fmt.Errorf("engine2: rebroadcast %s: %w", ent.Txid, err))
				continue
			}
			if err := e.J.MarkAt(ent.Txid, ent.Status, tip); err != nil {
				return mined, err
			}
			e.notify(Notice{Txid: ent.Txid, Kind: ent.Kind, What: "rebroadcast"})
		}
	}
	return mined, errors.Join(errs...)
}

// FinalDepth is how deep, in blocks counted from 1 at its own block, the
// proof that a void is dead must be before the void is final: one block
// can be reorganized away, and with it the proof.
const FinalDepth = 6

// finalize marks a void entry final (state2.Entry.Final) once the chain
// proves it dead for good: a replacement (a twin adopted, a rebuild) mined
// in its place, or an input spent by another mined transaction (a race
// another home won), FinalDepth blocks deep at the tip; or, for an orphan,
// a parent that is final. With no tip nothing is final. A
// final void is not asked about again and nothing waits on it, so the
// entry, and every entry that rode it, stops holding confirm back. A void
// with no such proof stays, to be undone if it mines, until VoidAge; a
// chain view that does not answer (an outpoint it no longer holds, say)
// is no proof, and no error: only a journal write fails it.
func (e *Engine) finalize(ctx context.Context, ent state2.Entry, tx *transaction.Transaction, ends map[string]state2.Entry, tip uint32, haveTip bool) error {
	if !haveTip {
		return nil
	}
	isDeep := func(h uint32) bool { return h > 0 && h+FinalDepth <= tip+1 }
	final, deep := false, true
	switch end, ok := ends[ent.Txid]; {
	case ok && end.Status == state2.Mined:
		final, deep = true, isDeep(end.Height)
	case ent.Orphan:
		for _, in := range tx.Inputs {
			if in.SourceTXID == nil {
				continue
			}
			if p, _, ok := e.J.Get(in.SourceTXID.String()); ok && p.Status == state2.Void && p.Final {
				final = true
				break
			}
		}
	default:
		by, conflict, err := e.conflicted(ctx, tx)
		if err != nil || !conflict {
			return nil //nolint:nilerr // no answer is no proof
		}
		st, err := e.Net.Status(ctx, by)
		final = err == nil && st.Mined
		deep = final && isDeep(st.Height)
	}
	if !final {
		return nil
	}
	if !deep {
		e.smu.Lock()
		e.shallow[ent.Txid] = true
		e.smu.Unlock()
		return nil
	}
	return e.J.MarkFinal(ent.Txid)
}

// Shallow is how many voids the last Confirm found proven dead by a mined
// transaction not yet FinalDepth blocks deep: they count until it is.
func (e *Engine) Shallow() int {
	e.smu.Lock()
	defer e.smu.Unlock()
	return len(e.shallow)
}

// Outstanding is how many journaled entries still wait on the network or
// the hosts: what Resend would send again (state2.Journal.Unsent), and what
// a confirmation pass at the tip asks the chain about, a void until it is
// final or state2.VoidAge blocks old (state2.Journal.Unconfirmed). Zero is a
// journal with nothing left to settle.
func (e *Engine) Outstanding(ctx context.Context) int {
	seen := map[string]bool{}
	for _, x := range e.J.Unconfirmed(e.tipOr0(ctx)) {
		seen[x.Txid] = true
	}
	for _, x := range e.J.Unsent() {
		seen[x.Txid] = true
	}
	return len(seen)
}

// Resend sends every transaction journaled and not known sent, in journal
// order (a tree before the carriers on it, a parent before its step), each
// with the sources journaled beside it. An entry refused for good, or a
// carrier still waiting for its tree, is reported and the rest go on; a
// passing error stops the run, since what follows may need what did not
// go.
func (e *Engine) Resend(ctx context.Context) error {
	if e.Net == nil {
		return ErrNoNet
	}
	var void []error
	// a rebuild a crash interrupted is finished first, and again before
	// every entry (an adoption may have replaced its parent); what cannot
	// be rebuilt yet is not sent on its old parents
	var waiting error
	resweep := func() (map[string]bool, error) {
		pending, err := e.sweep(ctx)
		if err != nil && !errors.Is(err, errPassing) {
			return nil, err
		}
		waiting = err
		return pending, nil
	}
	tried := map[string]bool{}
	blocked := map[string]bool{}
	for more := true; more; {
		more = false
		for _, ent := range e.J.Unsent() {
			if tried[ent.Txid] {
				continue
			}
			pending, err := resweep()
			if err != nil {
				return err
			}
			if pending[ent.Txid] {
				continue
			}
			tried[ent.Txid], more = true, true
			// as the journal holds it now: an adoption earlier in the
			// pass may have voided or rebuilt it
			cur, tx, ok := e.J.Get(ent.Txid)
			if !ok || tx == nil {
				return fmt.Errorf("engine2: journaled %s does not parse", ent.Txid)
			}
			if cur.Status == state2.Void || cur.Status == state2.Sent || (cur.Status == state2.Mined && cur.Hosted) {
				continue
			}
			srcs, err := sourcesOf(cur)
			if err != nil {
				return err
			}
			if blockedBy(blocked, cur, tx) {
				// a descendant of an entry the network did not take: its
				// parent must go first
				blocked[ent.Txid] = true
				continue
			}
			if err := e.settle(ctx, cur, tx, srcs...); err != nil {
				if errors.Is(err, ErrRefused) || errors.Is(err, ErrPending) || errors.Is(err, ErrUnmined) {
					void = append(void, err)
					continue
				}
				if errors.Is(err, ErrUnsent) {
					// independent chains behind it still go
					blocked[ent.Txid] = true
					void = append(void, err)
					continue
				}
				return err
			}
		}
	}
	if _, err := resweep(); err != nil {
		return err
	}
	return errors.Join(append(void, waiting)...)
}

// Dead says txid is void with no live end to a replacement chain: a twin
// adopted in its place keeps it alive.
func (e *Engine) Dead(txid string) bool {
	if end, ok := chains(e.J.List(nil))[txid]; ok {
		return end.Status == state2.Void
	}
	ent, _, ok := e.J.Get(txid)
	return ok && ent.Status == state2.Void
}

// blockedBy says ent spends, or waits on, an entry in blocked.
func blockedBy(blocked map[string]bool, ent state2.Entry, tx *transaction.Transaction) bool {
	if len(blocked) == 0 {
		return false
	}
	if blocked[ent.Tree] {
		return true
	}
	for _, in := range tx.Inputs {
		if in.SourceTXID != nil && blocked[in.SourceTXID.String()] {
			return true
		}
	}
	for _, h := range ent.Sources {
		if s, err := transaction.NewTransactionFromHex(h); err == nil && blocked[s.TxID().String()] {
			return true
		}
	}
	return false
}

// ChainTree builds and sends root's chain tree of n outputs.
func (e *Engine) ChainTree(ctx context.Context, rootKey *Keys, n int) (*transaction.Transaction, error) {
	tx, err := e.Builder.ChainTree(ctx, rootKey, n)
	if err != nil {
		return nil, err
	}
	return tx, e.send(ctx, state2.Entry{Kind: state2.KindTree, Issuer: "chain:" + hex.EncodeToString(rootKey.Pub())}, tx)
}

// SendToken journals and sends a token of the chain (hall, origin), with
// the transactions its inputs spend for the hosts.
func (e *Engine) SendToken(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	return e.send(ctx, state2.Entry{Kind: state2.KindToken, Hall: hall, Origin: originHex(origin)}, tx, sources...)
}

// Halt builds, journals and broadcasts a signer's halt of the chain at
// parentTx (Builder.Halt). It goes to the network only: the hosts hold
// tokens, and a halt is none.
func (e *Engine) Halt(ctx context.Context, parentTx *transaction.Transaction, parent *borgrec.Org, keys ...*Keys) (*transaction.Transaction, error) {
	tx, err := e.Builder.Halt(ctx, parentTx, parent, keys...)
	if err != nil {
		return nil, err
	}
	return tx, e.send(ctx, state2.Entry{Kind: state2.KindHalt}, tx, parentTx)
}

// Return journals and broadcasts tx, a payment of fee coins back to the
// wallet: to the network only, sent again and confirmed as any mineable
// entry, and its inputs are spent for the funder from the journal on.
func (e *Engine) Return(ctx context.Context, tx *transaction.Transaction) error {
	return e.send(ctx, state2.Entry{Kind: state2.KindReturn}, tx)
}

// free is issuer's first funding output that no carrier spends and no
// reservation holds: only outputs locked to its funding script, never a
// tree's change. It mints a new tree when every one is used. e.mu is held.
func (e *Engine) free(ctx context.Context, issuer *Keys) (*transaction.Transaction, uint32, error) {
	id := hex.EncodeToString(issuer.Pub())
	lock, err := borgrec.FundingScript(issuer.Pub())
	if err != nil {
		return nil, 0, err
	}
	for _, t := range e.J.Trees(id) {
		_, tx, ok := e.J.Get(t.Txid)
		if !ok || tx == nil {
			continue
		}
		used := e.J.UsedVouts(t.Txid)
		for v, o := range tx.Outputs {
			if o.LockingScript == nil || !bytes.Equal(*o.LockingScript, lock) {
				continue
			}
			if !slices.Contains(used, uint32(v)) {
				return tx, uint32(v), nil
			}
		}
	}
	n := e.TreeSize
	if n <= 0 {
		n = 48
	}
	tx, err := e.FundingTree(ctx, issuer, n)
	if err != nil {
		return nil, 0, err
	}
	// a tree the network did not take yet is journaled: a carrier on it
	// waits for its block (ErrPending), and confirm sends both
	if err := e.send(ctx, state2.Entry{Kind: state2.KindTree, Issuer: id}, tx); err != nil && !errors.Is(err, ErrUnsent) {
		return nil, 0, err
	}
	return tx, 0, nil
}

// NextOutput reserves issuer's next free funding output and journals the
// reservation: a grant's revocation outpoint is the output its carrier
// will spend, known before the grant is built. PublishOn takes it.
func (e *Engine) NextOutput(ctx context.Context, issuer *Keys) (*transaction.Transaction, uint32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	tree, vout, err := e.free(ctx, issuer)
	if err != nil {
		return nil, 0, err
	}
	if err := e.J.Reserve(hex.EncodeToString(issuer.Pub()), tree.TxID().String(), vout); err != nil {
		return nil, 0, err
	}
	return tree, vout, nil
}

// ErrNotReserved is a PublishOn on an output NextOutput did not reserve,
// or one a carrier already took.
var ErrNotReserved = errors.New("engine2: the output is not reserved")

// Publish makes a carrier of rec by issuer on its next free funding
// output, journals it and submits it to the hall's hosts. It returns the
// carrier and the tree it spends.
func (e *Engine) Publish(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, issuer *Keys, rec []byte) (*transaction.Transaction, *transaction.Transaction, error) {
	tree, vout, err := e.NextOutput(ctx, issuer)
	if err != nil {
		return nil, nil, err
	}
	tx, err := e.PublishOn(ctx, hall, origin, issuer, rec, tree, vout)
	return tx, tree, err
}

// PublishOn is Publish on the output NextOutput reserved. The carrier's
// journal entry is what consumes the reservation.
func (e *Engine) PublishOn(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, issuer *Keys, rec []byte, tree *transaction.Transaction, vout uint32) (*transaction.Transaction, error) {
	if e.Net == nil {
		return nil, ErrNoNet
	}
	tid := tree.TxID().String()
	v := vout
	sources, err := e.ancestry(ctx, hall, origin, rec, tree)
	if err != nil {
		return nil, err
	}
	ent := state2.Entry{Kind: state2.KindCarrier, Hall: hall, Origin: originHex(origin), Issuer: hex.EncodeToString(issuer.Pub()), Tree: tid, Vout: &v, Sources: hexes(sources)}
	e.mu.Lock()
	if !e.J.Reserved(tid, vout) {
		e.mu.Unlock()
		return nil, ErrNotReserved
	}
	tx, err := Carrier(ctx, issuer, rec, tree, vout)
	if err == nil {
		err = e.J.Add(ent, tx)
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	ent.Status = state2.Built
	return tx, e.settle(ctx, ent, tx, sources...)
}

// ErrNoPredecessor is a group record past gseq 0 whose predecessor
// carrier neither the journal nor Carrier gives.
var ErrNoPredecessor = errors.New("engine2: the group record's predecessor carrier is unknown")

// ancestry is what a carrier of rec on tree is submitted with: its tree,
// and for a group record past gseq 0 its predecessor carrier and that
// one's tree too, parents first (the hosts refuse it as beef without
// them: docs/host.md).
func (e *Engine) ancestry(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, rec []byte, tree *transaction.Transaction) ([]*transaction.Transaction, error) {
	g, err := borgrec.DecodeGroup(rec)
	if err != nil || g == nil || g.Seq == 0 {
		return []*transaction.Transaction{tree}, nil //nolint:nilerr // not a group record past gseq 0
	}
	id := chainhash.Hash(g.Prev).String()
	var pred, predTree *transaction.Transaction
	if pe, ptx, ok := e.J.Get(id); ok && ptx != nil && pe.Kind == state2.KindCarrier {
		pred = ptx
		if _, t, ok := e.J.Get(pe.Tree); ok && t != nil {
			predTree = t
		}
	}
	if (pred == nil || predTree == nil) && e.Carrier != nil {
		c, err := e.Carrier(ctx, hall, origin, g.Prev)
		if err != nil {
			return nil, fmt.Errorf("engine2: predecessor %s: %w", id, err)
		}
		if c != nil && len(c.Inputs) == 1 && c.Inputs[0].SourceTransaction != nil && c.TxID().String() == id {
			pred, predTree = c, c.Inputs[0].SourceTransaction
		}
	}
	if pred == nil || predTree == nil || len(pred.Inputs) != 1 || pred.Inputs[0].SourceTXID == nil ||
		*pred.Inputs[0].SourceTXID != *predTree.TxID() {
		return nil, fmt.Errorf("%w: %s", ErrNoPredecessor, id)
	}
	// a carrier goes unproven, the predecessor even when a host answers
	// it mined: the hosts refuse a proven one as beef
	if pred.MerklePath != nil {
		c, err := transaction.NewTransactionFromBytes(pred.Bytes())
		if err != nil {
			return nil, err
		}
		pred = c
	}
	out := []*transaction.Transaction{tree}
	if *predTree.TxID() != *tree.TxID() {
		out = append(out, predTree)
	}
	return append(out, pred), nil
}

// Release gives back an output NextOutput reserved and no carrier took.
func (e *Engine) Release(tree *transaction.Transaction, vout uint32, why string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.J.Release(tree.TxID().String(), vout, why)
}
