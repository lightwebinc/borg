package index_test

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
	"github.com/lightwebinc/borg/internal/vectors2"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// rig is a host over the host scenario's blocks with a clock.
type rig struct {
	h   *vectors2.Host
	ix  *index.Index
	clk *clock
	hd  *vectors2.Blocks
}

func newRig(t *testing.T) *rig {
	t.Helper()
	h := vectors2.BuildHost()
	clk := &clock{t: time.Unix(vectors2.Created, 0)}
	return &rig{h: h, clk: clk, hd: h.B, ix: index.New(index.Options{Headers: h.B, Now: clk.now})}
}

func (r *rig) submit(t *testing.T, beef []byte) (*index.Admission, [32]byte, error) {
	t.Helper()
	return r.ix.Submit(context.Background(), beef, nil, index.Host{Hall: vectors2.Hall, Headers: r.hd})
}

func (r *rig) all(t *testing.T) {
	t.Helper()
	for _, s := range r.h.Steps {
		r.hd.TipAt = s.Tip
		if s.BEEF == nil {
			continue
		}
		if _, _, err := r.submit(t, s.BEEF); err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
	}
	r.hd.TipAt = vectors2.HostTip
}

// policies are n policy definitions by the root, each on output vout of
// tree, each of its own role so each has its own commitment.
func policies(t *testing.T, r *rig, tree *transaction.Transaction, vout uint32, n int) []*transaction.Transaction {
	t.Helper()
	var out []*transaction.Transaction
	for i := 0; i < n; i++ {
		p := &borgrec.Policy{Head: borgrec.Head{Hall: vectors2.Hall, Origin: r.h.A.Origin, Issuer: vectors2.Root.Pub()},
			Kind: borgrec.KindDefinition, Role: "role-" + string(rune('a'+i)), Permissions: []string{"bweb/page/read"}, Created: vectors2.Created}
		rec, err := p.Encode()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, vectors2.CarrierTx(vectors2.Root, rec, tree, vout, vectors2.CarrierOpts{}))
	}
	return out
}

func TestUncommittedCapPerFundingOutpoint(t *testing.T) {
	r := newRig(t)
	fund := r.h.Txs["grant-1"]
	tree := treeOf(t, r, fund)
	cs := policies(t, r, tree, 9, index.Cap+1)
	sort.Slice(cs, func(i, j int) bool {
		a, b := borgrec.Txid(cs[i]), borgrec.Txid(cs[j])
		return bytes.Compare(a[:], b[:]) < 0
	})
	// The eight highest first, then the lowest: the lowest pushes the
	// highest out.
	for _, c := range cs[1:] {
		if _, _, err := r.submit(t, r.hd.BEEF(tree, c)); err != nil {
			t.Fatal(err)
		}
	}
	_, evicted, err := r.submit(t, r.hd.BEEF(tree, cs[0]))
	if err != nil || evicted != borgrec.Txid(cs[len(cs)-1]) {
		t.Fatalf("the lowest commitment is kept and pushes out the highest: %v", err)
	}
	// The highest, offered again, is past the cap: not yet.
	_, _, err = r.submit(t, r.hd.BEEF(tree, cs[len(cs)-1]))
	if !errors.Is(err, index.ErrCap) || !index.NotYet[index.Reason(err)] {
		t.Fatalf("past the cap: %v", err)
	}
}

func treeOf(t *testing.T, r *rig, carrier *transaction.Transaction) *transaction.Transaction {
	t.Helper()
	id := chainhash.Hash(*carrier.Inputs[0].SourceTXID)
	for _, s := range r.h.Steps {
		for _, tx := range s.Txs {
			if chainhash.Hash(*tx.TxID()) == id {
				return tx
			}
		}
	}
	t.Fatal("no tree")
	return nil
}

// stepOnTip is a step by the scenario's signer on the tip of A, its lists
// add and remove applied to the state the host holds; mined at height.
func stepOnTip(t *testing.T, r *rig, height uint32, set borgrec.SetKind, add, remove []borgrec.Entry) []byte {
	t.Helper()
	ctx := context.Background()
	v := r.ix.View(ctx, r.h.A)
	tipTx, ok := r.ix.Tx(v.Walk.Tip)
	if !ok {
		t.Fatal("no tip")
	}
	o := vectors2.Next(tipTx, v.Walk.TipOrg, vectors2.HostDevice)
	o.Sets = vectors2.Keep(v.Sets)
	o.Sets[set], _ = vectors2.Apply(v.Sets.State[set], add, remove)
	tx := vectors2.StepTx(tipTx, v.Walk.TipOrg, o, vectors2.HostDevice)
	r.hd.Mine(height, tx)
	return r.hd.BEEF(tipTx, tx)
}

func TestACarrierRefusedUnderTheCapIsAdmittedAfterItsToken(t *testing.T) {
	r := newRig(t)
	r.all(t)
	tree := treeOf(t, r, r.h.Txs["grant-1"])
	cs := policies(t, r, tree, 10, index.Cap+1)
	sort.Slice(cs, func(i, j int) bool {
		a, b := borgrec.Txid(cs[i]), borgrec.Txid(cs[j])
		return bytes.Compare(a[:], b[:]) < 0
	})
	for _, c := range cs[:index.Cap] {
		if _, _, err := r.submit(t, r.hd.BEEF(tree, c)); err != nil {
			t.Fatal(err)
		}
	}
	last := cs[index.Cap]
	if _, _, err := r.submit(t, r.hd.BEEF(tree, last)); !errors.Is(err, index.ErrCap) {
		t.Fatalf("past the cap: %v", err)
	}
	p, err := index.ReadCarrier(last)
	if err != nil {
		t.Fatal(err)
	}
	_, e, _ := p.Entry()
	if _, _, err := r.submit(t, stepOnTip(t, r, 160, borgrec.SetPolicy, []borgrec.Entry{e}, nil)); err != nil {
		t.Fatalf("the committing step: %v", err)
	}
	if _, _, err := r.submit(t, r.hd.BEEF(tree, last)); err != nil {
		t.Fatalf("committed, it is kept whatever the cap: %v", err)
	}
	if n := r.ix.Counts(); n.Uncommitted != index.Cap+1 { // the eight, and the scenario's own uncommitted grant
		t.Fatalf("uncommitted %d", n.Uncommitted)
	}
}

func TestRetention(t *testing.T) {
	r := newRig(t)
	r.all(t)
	ctx := context.Background()
	id := func(name string) [32]byte { return borgrec.Txid(r.h.Txs[name]) }
	start := r.clk.t

	r.clk.t = start.Add(index.UncommittedFloor - time.Second)
	if got := r.ix.Prune(ctx); len(got) != 0 {
		t.Fatalf("dropped before the floor: %d", len(got))
	}
	r.clk.t = start.Add(index.UncommittedFloor)
	got := r.ix.Prune(ctx)
	if len(got) != 1 || got[0] != id("grant-uncommitted") {
		t.Fatalf("the uncommitted grant leaves at 24 hours: %x", got)
	}

	// Committed and in the state (current, or mismatch): kept, prune after
	// prune, past 31 days.
	for d := 0; d < 40; d += 5 {
		r.clk.t = start.Add(time.Duration(d) * 24 * time.Hour)
		if got := r.ix.Prune(ctx); len(got) != 0 {
			t.Fatalf("day %d: a committed carrier dropped: %x", d, got)
		}
	}
	// grant-1 leaves the roll: kept 31 days from the last prune that saw it.
	g1 := r.h.Carriers["grant-1"]
	_, e, _ := g1.Entry()
	if _, _, err := r.submit(t, stepOnTip(t, r, 161, borgrec.SetRoll, nil, []borgrec.Entry{e})); err != nil {
		t.Fatal(err)
	}
	seen := r.clk.t
	r.clk.t = seen.Add(index.CurrentFloor - time.Second)
	if got := r.ix.Prune(ctx); len(got) != 0 {
		t.Fatalf("dropped before 31 days: %x", got)
	}
	r.clk.t = seen.Add(index.CurrentFloor)
	got = r.ix.Prune(ctx)
	if len(got) != 1 || got[0] != id("grant-1") {
		t.Fatalf("grant-1 leaves at 31 days: %x", got)
	}
	// Tokens are never dropped, voided ones included.
	if !r.ix.HasToken(id("token-4")) {
		t.Fatal("a voided token dropped")
	}
	// A dropped carrier offered again is admitted again.
	if _, _, err := r.submit(t, r.hd.BEEF(treeOf(t, r, r.h.Txs["grant-1"]), r.h.Txs["grant-1"])); err != nil {
		t.Fatal(err)
	}
}

func TestUnionPath(t *testing.T) {
	b := vectors2.NewBlocks(10)
	var txs []*transaction.Transaction
	for i := 0; i < 5; i++ {
		txs = append(txs, vectors2.ChainTree(vectors2.Root, 1, string(rune('a'+i))))
	}
	b.Mine(5, txs...)
	ids := func(n ...int) []chainhash.Hash {
		var out []chainhash.Hash
		for _, i := range n {
			out = append(out, chainhash.Hash(*txs[i].TxID()))
		}
		return out
	}
	for _, set := range [][]int{{0}, {4}, {0, 1}, {0, 4}, {1, 2, 3}, {0, 1, 2, 3, 4}} {
		mp := b.Path(5, ids(set...)...)
		if !index.UnionPath(mp, ids(set...)) {
			t.Fatalf("%v: the union path", set)
		}
		root, err := mp.ComputeRoot(&ids(set...)[0])
		if ok, _ := b.IsValidRootForHeight(context.Background(), root, 5); err != nil || !ok {
			t.Fatalf("%v: root", set)
		}
		if len(set) > 1 && index.UnionPath(mp, ids(set[1:]...)) {
			t.Fatalf("%v: a path flagging more than the transactions named", set)
		}
	}
	// A path with a leaf it does not need.
	mp := b.Path(5, ids(0, 3)...)
	if index.UnionPath(mp, ids(0)) {
		t.Fatal("an extra leaf")
	}
	// A path missing a sibling it needs.
	mp = b.Path(5, ids(2)...)
	mp.Path[1] = nil
	if index.UnionPath(mp, ids(2)) {
		t.Fatal("a missing sibling")
	}
}

func TestQuestionBounds(t *testing.T) {
	ok := func(q string) {
		t.Helper()
		if _, err := index.ParseQuestion([]byte(q)); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	bad := func(q string) {
		t.Helper()
		if _, err := index.ParseQuestion([]byte(q)); !errors.Is(err, index.ErrQuestion) {
			t.Fatalf("%s: %v", q, err)
		}
	}
	o := `"origin":"` + string(bytes.Repeat([]byte("ab"), 36)) + `"`
	h := `"hall":"` + vectors2.Hall + `"`
	ok(`{"class":"set",` + h + `,` + o + `,"set":"index","limit":1024}`)
	bad(`{"class":"set",` + h + `,` + o + `,"set":"index","limit":1025}`)
	bad(`{"class":"set",` + h + `,` + o + `,"set":"members"}`)
	bad(`{"class":"set",` + h + `,` + o + `}`)
	bad(`{"class":"path",` + h + `,` + o + `,"limit":-1}`)
	bad(`{"class":"org",` + h + `,` + o + `} {}`)
	bad(`{"class":"origins",` + h + `,"key":"` + string(bytes.Repeat([]byte("00"), 33)) + `"}`)
	bad(`{"class":"group",` + h + `,` + o + `,"group":"abcd"}`)
	ok(`{"class":"carrier",` + h + `,` + o + `,"commitment":"` + string(bytes.Repeat([]byte("cd"), 32)) + `"}`)
}

// TestSubmissionBEEF assembles every scenario submission from the
// transactions and their own proofs, as a replayer does, and admits it.
func TestSubmissionBEEF(t *testing.T) {
	r := newRig(t)
	for _, s := range r.h.Steps {
		if s.BEEF == nil {
			continue
		}
		r.hd.TipAt = s.Tip
		b, err := index.SubmissionBEEF(s.Txs...)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		if _, err := index.Admit(context.Background(), b, nil, index.Host{Hall: vectors2.Hall, Headers: r.hd}); err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
	}
}

// The cap is spec's: 8 uncommitted carriers per funding outpoint.
func TestCapIsEight(t *testing.T) {
	if index.Cap != 8 {
		t.Fatalf("cap %d", index.Cap)
	}
}

// A committed carrier on the outpoint does not count toward the cap: with
// one committed, eight uncommitted are still kept beside it.
func TestCommittedCarriersAreOutsideTheCap(t *testing.T) {
	r := newRig(t)
	r.all(t)
	tree := treeOf(t, r, r.h.Txs["grant-1"])
	cs := policies(t, r, tree, 11, 9)
	p, err := index.ReadCarrier(cs[0])
	if err != nil {
		t.Fatal(err)
	}
	_, e, _ := p.Entry()
	if _, _, err := r.submit(t, stepOnTip(t, r, 161, borgrec.SetPolicy, []borgrec.Entry{e}, nil)); err != nil {
		t.Fatal(err)
	}
	for i, c := range cs {
		if _, evicted, err := r.submit(t, r.hd.BEEF(tree, c)); err != nil || evicted != ([32]byte{}) {
			t.Fatalf("carrier %d: %v, evicted %x", i, err, evicted)
		}
	}
}
