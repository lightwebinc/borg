package engine2

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/state2"
)

// Net sends what the engine builds. Broadcast gives a mineable
// transaction (a tree, a token) to the network; Submit gives a token or a
// carrier, with what it spends, to the hall's hosts.
type Net interface {
	Broadcast(ctx context.Context, tx *transaction.Transaction) error
	Submit(ctx context.Context, hall string, tx *transaction.Transaction, sources ...*transaction.Transaction) error
}

// Engine builds, journals and sends.
type Engine struct {
	Builder
	J   *state2.Journal
	Net Net
	// TreeSize is the outputs of a carrier funding tree; 0 is 48.
	TreeSize int
}

// ErrNoNet is a send with no Net.
var ErrNoNet = errors.New("engine2: no network")

func originHex(o [borgrec.OriginLen]byte) string { return hex.EncodeToString(o[:]) }

// send journals tx as built, then sends it, then marks it sent. A crash
// between the two leaves it built: Resend sends the same bytes again.
func (e *Engine) send(ctx context.Context, ent state2.Entry, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	if e.Net == nil {
		return ErrNoNet
	}
	if err := e.J.Add(ent, tx); err != nil {
		return err
	}
	return e.deliver(ctx, ent, tx, sources...)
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
	return e.J.Mark(tx.TxID().String(), state2.Sent, 0)
}

// Resend sends every transaction journaled and not known sent, in journal
// order (a tree before the carriers on it, a parent before its step).
func (e *Engine) Resend(ctx context.Context) error {
	if e.Net == nil {
		return ErrNoNet
	}
	for _, ent := range e.J.Unsent() {
		_, tx, ok := e.J.Get(ent.Txid)
		if !ok {
			return fmt.Errorf("engine2: journaled %s does not parse", ent.Txid)
		}
		var srcs []*transaction.Transaction
		if ent.Kind == state2.KindCarrier {
			if _, t, ok := e.J.Get(ent.Tree); ok {
				srcs = append(srcs, t)
			}
		}
		if err := e.deliver(ctx, ent, tx, srcs...); err != nil {
			return err
		}
	}
	return nil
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

// tree is issuer's funding tree with an output no carrier spends yet,
// minting a new tree when every one is used.
func (e *Engine) tree(ctx context.Context, issuer *Keys) (*transaction.Transaction, uint32, error) {
	id := hex.EncodeToString(issuer.Pub())
	for _, t := range e.J.Trees(id) {
		_, tx, ok := e.J.Get(t.Txid)
		if !ok {
			continue
		}
		used := e.J.UsedVouts(t.Txid)
		for v := range tx.Outputs {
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

// Publish makes a carrier of rec by issuer on its next free funding
// output, journals it and submits it to the hall's hosts. It returns the
// carrier and the tree it spends.
func (e *Engine) Publish(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, issuer *Keys, rec []byte) (*transaction.Transaction, *transaction.Transaction, error) {
	tree, vout, err := e.tree(ctx, issuer)
	if err != nil {
		return nil, nil, err
	}
	tx, err := Carrier(ctx, issuer, rec, tree, vout)
	if err != nil {
		return nil, nil, err
	}
	v := vout
	ent := state2.Entry{Kind: state2.KindCarrier, Hall: hall, Origin: originHex(origin), Issuer: hex.EncodeToString(issuer.Pub()), Tree: tree.TxID().String(), Vout: &v}
	return tx, tree, e.send(ctx, ent, tx, tree)
}

// NextOutput is the next free output of issuer's funding trees, minting a
// tree when needed: a grant's revocation outpoint is the output its
// carrier will spend, known before the grant is built.
func (e *Engine) NextOutput(ctx context.Context, issuer *Keys) (*transaction.Transaction, uint32, error) {
	return e.tree(ctx, issuer)
}
