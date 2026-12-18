package e2e

import (
	"context"
	"strconv"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"

	"github.com/lightwebinc/overlay-engine/pkg/hosttest"
	"github.com/lightwebinc/overlay-engine/pkg/module"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/internal/vectors2"
	borgmod "github.com/lightwebinc/borg/module"
	"github.com/lightwebinc/borg/reader"
)

// name is the module's name here: the engine's own borg module (v1) is
// not linked.
const name = "borg2"

func init() {
	module.Register(name, func(h module.Host) (module.Module, error) {
		m, err := borgmod.New(h.Contract(), h.Env())
		if err != nil {
			return module.Module{}, err
		}
		h.Go(func(ctx context.Context) { _ = m.Start(ctx) })
		return m.Module, nil
	})
}

// spends answers the scenario's outpoints from the transactions it mined,
// "unspent" as of the tip.
type spends struct {
	b  *vectors2.Blocks
	by map[[borgrec.OriginLen]byte][32]byte
}

func (s spends) Spend(_ context.Context, o [borgrec.OriginLen]byte) (reader.Spend, error) {
	if id, ok := s.by[o]; ok {
		return reader.Spend{Spent: true, Txid: id}, nil
	}
	return reader.Spend{AsOf: hashAt(s.b.TipAt), AsOfHeight: s.b.TipAt}, nil
}

func hashAt(h uint32) chainhash.Hash { return chainhash.Hash(vectors2.Label("e2e/block/%d", h)) }

type headers struct{ *vectors2.Blocks }

func (h headers) HashAt(_ context.Context, height uint32) (chainhash.Hash, error) {
	return hashAt(height), nil
}

// TestScenarioThroughEngine submits the host scenario (B1 and B2 vectors)
// to the engine host over HTTP, asks the lookups through hostclient, and
// reads organization A with a reader that knows nothing but the engine's
// answers, its own headers and spends.
func TestScenarioThroughEngine(t *testing.T) {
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
	c := &hostclient.Client{Base: host.URL()}
	ctx := context.Background()
	admitted := 0
	for _, s := range h.Steps {
		if s.BEEF == nil {
			continue
		}
		hdr.Set(0, roots[0], s.Tip)
		steak, err := c.Submit(ctx, []string{borgrec.Topic(vectors2.Hall)}, s.BEEF)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		admitted += len(steak[borgrec.Topic(vectors2.Hall)].OutputsToAdmit)
	}
	hdr.Set(0, roots[0], vectors2.HostTip)
	if admitted == 0 {
		t.Fatal("nothing admitted")
	}

	// path, through the client: the canonical path, with proofs.
	txs, err := c.Chain(ctx, vectors2.Hall, h.A.Origin)
	if err != nil || len(txs) == 0 {
		t.Fatalf("chain: %d %v", len(txs), err)
	}
	for _, tx := range txs {
		if tx.MerklePath == nil {
			t.Fatal("a path token without its proof")
		}
	}
	// token, voided ones included.
	status := map[string]int{}
	for name, tx := range h.Txs {
		id := borgrec.Txid(tx)
		if _, ok := h.B.Height(chainhash.Hash(id)); !ok {
			continue
		}
		o, err := c.Token(ctx, vectors2.Hall, id)
		if err != nil {
			t.Fatalf("token %s: %v", name, err)
		}
		if o != nil {
			status[str(o.Context["status"])]++
		}
	}
	t.Logf("token statuses %v", status)
	if status["voided"] == 0 {
		t.Fatalf("no voided token answered by txid: %v", status)
	}
	// carrier: each committed carrier comes with its funding tree.
	got := 0
	for _, car := range h.Carriers {
		tx, err := c.Carrier(ctx, vectors2.Hall, car.Head.Origin, car.Commitment)
		if err != nil {
			t.Fatal(err)
		}
		if tx != nil {
			if _, err := borgrec.CheckCarrierTx(tx, tx.Inputs[0].SourceTransaction); err != nil {
				t.Fatalf("carrier: %v", err)
			}
			got++
		}
	}
	if got == 0 {
		t.Fatal("no carrier answered")
	}

	// origins under A's root key: A is among them.
	os, err := hostclient.OriginsOf(ctx, []*hostclient.Client{c}, vectors2.Hall, vectors2.Root.Pub(), hostclient.Options{Min: 1})
	if err != nil {
		t.Fatalf("origins: %v", err)
	}
	foundA := false
	for _, x := range os {
		foundA = foundA || x == h.A.Origin
	}
	if !foundA {
		t.Fatalf("origins under the root: %x", os)
	}

	// A reader with only the engine for a host walks A to its tip.
	by := map[[borgrec.OriginLen]byte][32]byte{}
	for _, tx := range h.Txs {
		id := borgrec.Txid(tx)
		if _, ok := h.B.Height(chainhash.Hash(id)); !ok {
			continue
		}
		for _, in := range tx.Inputs {
			var p [32]byte
			copy(p[:], in.SourceTXID[:])
			by[borgrec.Outpoint(p, in.SourceTxOutIndex)] = id
		}
	}
	r := &reader.Reader{
		Hosts:   []reader.Host{c.ForHall(vectors2.Hall)},
		Spends:  spends{b: h.B, by: by},
		Headers: headers{h.B},
	}
	o, err := r.Read(ctx, vectors2.Hall, h.A.Origin)
	if err != nil {
		t.Fatalf("read: %v (faults %v)", err, o.Faults)
	}
	tip, err := c.Org(ctx, vectors2.Hall, h.A.Origin)
	if err != nil || len(tip) == 0 || tip[len(tip)-1].Txid != o.Walk.Tip {
		t.Fatalf("the reader's tip is not the host's: %v", err)
	}
	t.Logf("A: %d root tokens, %d steps, status %s", len(o.Walk.Spine), len(o.Walk.Steps), o.Status)
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
