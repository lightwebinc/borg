package e2e

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/nodeapi"
	"github.com/lightwebinc/overlay-engine/pkg/hosttest"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/internal/vectors2"
	"github.com/lightwebinc/borg/netadapter"
)

// proofs answers proofs from the scenario's blocks.
type proofs struct{ b *vectors2.Blocks }

func (p proofs) Proof(_ context.Context, txid string) (*transaction.MerklePath, uint32, error) {
	id, err := chainhash.NewHashFromHex(txid)
	if err != nil {
		return nil, 0, err
	}
	h, ok := p.b.Height(*id)
	if !ok {
		return nil, 0, nodeapi.ErrNotMined
	}
	return p.b.Path(h, *id), h, nil
}

// minedCarriers answers a proof for every carrier too, as if each were
// mined: netadapter must still send a carrier (a group record's
// predecessor included) unproven, or the host refuses it as beef.
type minedCarriers struct {
	proofs
	carriers map[chainhash.Hash]bool
}

func (p minedCarriers) Proof(ctx context.Context, txid string) (*transaction.MerklePath, uint32, error) {
	id, err := chainhash.NewHashFromHex(txid)
	if err != nil {
		return nil, 0, err
	}
	if p.carriers[*id] {
		yes := true
		return transaction.NewMerklePath(1, [][]*transaction.PathElement{{{Offset: 0, Hash: id, Txid: &yes}}}), 1, nil
	}
	return p.proofs.Proof(ctx, txid)
}

// carrierHeaders are the scenario's headers, which also hold the block
// minedCarriers puts each carrier in alone (its root is its txid).
type carrierHeaders struct {
	*vectors2.Blocks
	carriers map[chainhash.Hash]bool
}

func (c carrierHeaders) IsValidRootForHeight(ctx context.Context, root *chainhash.Hash, height uint32) (bool, error) {
	if height == 1 && c.carriers[*root] {
		return true, nil
	}
	return c.Blocks.IsValidRootForHeight(ctx, root, height)
}

// subject is the transaction of a BEEF no other spends, and the rest.
func subject(t *testing.T, raw []byte) (*transaction.Transaction, []*transaction.Transaction) {
	t.Helper()
	b, err := transaction.NewBeefFromBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	spent := map[chainhash.Hash]bool{}
	for _, bt := range b.Transactions {
		for _, in := range bt.Transaction.Inputs {
			spent[*in.SourceTXID] = true
		}
	}
	var tx *transaction.Transaction
	var rest []*transaction.Transaction
	for id, bt := range b.Transactions {
		if !spent[id] {
			tx = bt.Transaction
		} else {
			rest = append(rest, bt.Transaction)
		}
	}
	return tx, rest
}

// TestNetadapterSubmitThroughEngine: netadapter's Submit against borg's
// own v2 host module: a submission admits, its resubmission (a duplicate
// the module answers with nothing admitted) still counts, a group record
// past gseq 0 goes with its predecessor and that one's tree (the module
// refuses it as beef without them), every carrier goes unproven though
// the proof source answers one for it (as for a mined predecessor), and a
// carrier the module refuses is ErrRefused.
func TestNetadapterSubmitThroughEngine(t *testing.T) {
	h := vectors2.BuildHost()
	roots := map[uint32]chainhash.Hash{}
	for hs, rs := range h.B.Roots() {
		n, _ := strconv.ParseUint(hs, 10, 32)
		r, err := chainhash.NewHashFromHex(rs)
		if err != nil {
			t.Fatal(err)
		}
		roots[uint32(n)] = *r
	}
	hdr := hosttest.NewHeaders(t, vectors2.HostTip, roots)
	host := hosttest.New(t, hosttest.Options{
		Modules: []string{name},
		Settings: map[string]string{
			"OVERLAY_TOPICS": borgrec.Topic(vectors2.Hall),
			"BORG_HALLS":     vectors2.Hall,
			"BORG_STATE_DIR": t.TempDir(),
		},
		Headers: hdr,
	})
	carriers := map[chainhash.Hash]bool{}
	for _, s := range h.Steps {
		for _, tx := range s.Txs {
			if tx.LockTime == borgrec.CarrierLockTime {
				carriers[*tx.TxID()] = true
			}
		}
	}
	n := &netadapter.Net{
		Hosts:   []*hostclient.Client{{Base: host.URL()}},
		Min:     1,
		Headers: carrierHeaders{h.B, carriers},
		Proofs:  []nodeapi.ProofSource{minedCarriers{proofs{h.B}, carriers}},
	}
	ctx := context.Background()
	kinds := map[string]bool{}
	for _, s := range h.Steps {
		if s.BEEF == nil || len(s.Txs) == 0 {
			continue
		}
		if s.Name == "token-1" {
			break // the scenario's later steps are built to be read, not admitted whole
		}
		tx, srcs := s.Txs[len(s.Txs)-1], s.Txs[:len(s.Txs)-1]
		if !direct(tx, srcs) {
			kinds["ancestry"] = true // a group record past gseq 0: its predecessor and that one's tree
		}
		kind := "token"
		if tx.LockTime == borgrec.CarrierLockTime {
			kind = "carrier"
		}
		for i, what := range []string{"submit", "resubmit"} {
			if err := n.Submit(ctx, vectors2.Hall, tx, srcs...); err != nil {
				t.Fatalf("%s %s (%d): %v", what, s.Name, i, err)
			}
		}
		kinds[kind] = true
	}
	if !kinds["token"] || !kinds["carrier"] || !kinds["ancestry"] {
		t.Fatalf("resubmitted only %v", kinds)
	}
	for _, r := range h.Refusals {
		if r.Want != "mineable" {
			continue
		}
		tx, srcs := subject(t, r.BEEF)
		if err := n.Submit(ctx, vectors2.Hall, tx, srcs...); !errors.Is(err, engine2.ErrRefused) {
			t.Fatalf("a bad carrier: %v", err)
		}
		return
	}
	t.Fatal("no bad carrier in the scenario")
}

// direct says every source is a parent of tx.
func direct(tx *transaction.Transaction, srcs []*transaction.Transaction) bool {
	parent := map[chainhash.Hash]bool{}
	for _, in := range tx.Inputs {
		parent[*in.SourceTXID] = true
	}
	for _, s := range srcs {
		if !parent[*s.TxID()] {
			return false
		}
	}
	return true
}

// unmined hides the proofs of the transactions it names.
type unmined struct {
	nodeapi.ProofSource
	hide map[chainhash.Hash]bool
}

func (u unmined) Proof(ctx context.Context, txid string) (*transaction.MerklePath, uint32, error) {
	id, err := chainhash.NewHashFromHex(txid)
	if err != nil {
		return nil, 0, err
	}
	if u.hide[*id] {
		return nil, 0, nodeapi.ErrNotMined
	}
	return u.ProofSource.Proof(ctx, txid)
}

// TestHostWantsMinedTree: the v2 host refuses a carrier whose funding tree
// is not yet proven (the lab's group create: "BEEF: missing previous
// transaction"), and admits the same carrier once it is: the engine holds
// a carrier until its tree mines (TestCarrierWaitsForMinedTree).
func TestHostWantsMinedTree(t *testing.T) {
	h := vectors2.BuildHost()
	roots := map[uint32]chainhash.Hash{}
	for hs, rs := range h.B.Roots() {
		n, _ := strconv.ParseUint(hs, 10, 32)
		r, err := chainhash.NewHashFromHex(rs)
		if err != nil {
			t.Fatal(err)
		}
		roots[uint32(n)] = *r
	}
	hdr := hosttest.NewHeaders(t, vectors2.HostTip, roots)
	host := hosttest.New(t, hosttest.Options{
		Modules: []string{name},
		Settings: map[string]string{
			"OVERLAY_TOPICS": borgrec.Topic(vectors2.Hall),
			"BORG_HALLS":     vectors2.Hall,
			"BORG_STATE_DIR": t.TempDir(),
		},
		Headers: hdr,
	})
	ctx := context.Background()
	for _, s := range h.Steps {
		if s.BEEF == nil || len(s.Txs) != 2 {
			continue
		}
		tx, tree := s.Txs[1], s.Txs[0]
		if tx.LockTime != borgrec.CarrierLockTime {
			continue
		}
		net := func(p nodeapi.ProofSource) *netadapter.Net {
			return &netadapter.Net{Hosts: []*hostclient.Client{{Base: host.URL()}}, Min: 1, Headers: h.B, Proofs: []nodeapi.ProofSource{p}}
		}
		hidden := net(unmined{proofs{h.B}, map[chainhash.Hash]bool{*tree.TxID(): true}})
		if err := hidden.Submit(ctx, vectors2.Hall, tx, tree); err == nil {
			t.Fatalf("%s: a carrier on an unproven tree was admitted", s.Name)
		}
		if err := net(proofs{h.B}).Submit(ctx, vectors2.Hall, tx, tree); err != nil {
			t.Fatalf("%s on its mined tree: %v", s.Name, err)
		}
		return
	}
	t.Fatal("no carrier step in the scenario")
}
