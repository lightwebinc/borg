package engine2

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/state2"
)

// Net sends what the engine builds. Broadcast gives a mineable
// transaction (a tree, a token) to the network; Submit gives a token or a
// carrier, with what it spends, to the hall's hosts.
//
// An error that wraps ErrRefused is final: sending the same bytes again
// can never succeed (a double spend, a refusal by the contract). Any other
// error is taken as passing (the network or a host down) and the entry
// stays to be sent again.
type Net interface {
	Broadcast(ctx context.Context, tx *transaction.Transaction) error
	Submit(ctx context.Context, hall string, tx *transaction.Transaction, sources ...*transaction.Transaction) error
}

// ErrRefused marks a final refusal from Net.
var ErrRefused = errors.New("engine2: refused for good")

// Notice is something the engine did on its own that its caller should
// see: an entry made void.
type Notice struct {
	Txid string
	Kind string
	Err  error
}

// Engine builds, journals and sends.
type Engine struct {
	Builder
	J   *state2.Journal
	Net Net
	// TreeSize is the outputs of a carrier funding tree; 0 is 48.
	TreeSize int
	// Notify, when set, hears of every entry made void.
	Notify func(Notice)

	mu sync.Mutex // one tree choice at a time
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
	if err := e.J.Add(ent, tx); err != nil {
		return err
	}
	return e.settle(ctx, ent, tx, sources...)
}

// settle delivers one entry and records the outcome.
func (e *Engine) settle(ctx context.Context, ent state2.Entry, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	err := e.deliver(ctx, ent, tx, sources...)
	if err == nil {
		return e.J.Mark(tx.TxID().String(), state2.Sent, 0)
	}
	if errors.Is(err, ErrRefused) {
		if merr := e.J.MarkNote(tx.TxID().String(), state2.Void, 0, err.Error()); merr != nil {
			return merr
		}
		if e.Notify != nil {
			e.Notify(Notice{Txid: tx.TxID().String(), Kind: ent.Kind, Err: err})
		}
	}
	return err
}

func (e *Engine) deliver(ctx context.Context, ent state2.Entry, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	if ent.Kind != state2.KindCarrier {
		if err := e.Net.Broadcast(ctx, tx); err != nil {
			return fmt.Errorf("engine2: broadcast %s: %w", tx.TxID(), err)
		}
	}
	if ent.Hall != "" {
		if err := e.Net.Submit(ctx, ent.Hall, tx, sources...); err != nil {
			return fmt.Errorf("engine2: submit %s: %w", tx.TxID(), err)
		}
	}
	return nil
}

// Resend sends every transaction journaled and not known sent, in journal
// order (a tree before the carriers on it, a parent before its step), each
// with the sources journaled beside it. An entry refused for good is made
// void (with a notice) and the rest go on; a passing error stops the run,
// since what follows may need what did not go.
func (e *Engine) Resend(ctx context.Context) error {
	if e.Net == nil {
		return ErrNoNet
	}
	var void []error
	for _, ent := range e.J.Unsent() {
		_, tx, ok := e.J.Get(ent.Txid)
		if !ok {
			return fmt.Errorf("engine2: journaled %s does not parse", ent.Txid)
		}
		srcs := make([]*transaction.Transaction, 0, len(ent.Sources))
		for _, h := range ent.Sources {
			s, err := transaction.NewTransactionFromHex(h)
			if err != nil {
				return fmt.Errorf("engine2: a source of %s does not parse: %w", ent.Txid, err)
			}
			srcs = append(srcs, s)
		}
		if err := e.settle(ctx, ent, tx, srcs...); err != nil {
			if errors.Is(err, ErrRefused) {
				void = append(void, err)
				continue
			}
			return err
		}
	}
	return errors.Join(void...)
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
		if !ok {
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
	if err := e.send(ctx, state2.Entry{Kind: state2.KindTree, Issuer: id}, tx); err != nil {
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

// PublishOn is Publish on the output NextOutput reserved.
func (e *Engine) PublishOn(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, issuer *Keys, rec []byte, tree *transaction.Transaction, vout uint32) (*transaction.Transaction, error) {
	tid := tree.TxID().String()
	e.mu.Lock()
	if !e.J.Reserved(tid, vout) {
		e.mu.Unlock()
		return nil, ErrNotReserved
	}
	tx, err := Carrier(ctx, issuer, rec, tree, vout)
	if err != nil {
		e.mu.Unlock()
		return nil, err
	}
	if err := e.J.Mark(state2.ReserveID(tid, vout), state2.Sent, 0); err != nil {
		e.mu.Unlock()
		return nil, err
	}
	e.mu.Unlock()
	v := vout
	ent := state2.Entry{Kind: state2.KindCarrier, Hall: hall, Origin: originHex(origin), Issuer: hex.EncodeToString(issuer.Pub()), Tree: tid, Vout: &v}
	return tx, e.send(ctx, ent, tx, tree)
}
