package borgrec_test

import (
	"testing"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
)

func chain(t *testing.T) (tree, t0 *transaction.Transaction, o0 *borgrec.Org) {
	tree = v2.ChainTree(v2.Root, 1, "rules")
	o0 = sample()
	o0.Signers = v2.Signers(v2.AllPerms, v2.Devices[0])
	o0.Origin = borgrec.Outpoint(borgrec.Txid(tree), 0)
	t0 = v2.Token(o0, v2.Root.Child(borgrec.KeyOrg), v2.In{Tx: tree, Keys: []*ec.PrivateKey{v2.Root.Child(borgrec.KeyChain)}, Unlock: v2.UnlockOne})
	if _, err := borgrec.CheckFirstTx(t0); err != nil {
		t.Fatal(err)
	}
	return
}

func stepOf(parentTx *transaction.Transaction, parent *borgrec.Org) *borgrec.Org {
	o := *parent
	o.Seq, o.Prev, o.Base, o.By = parent.Seq+1, borgrec.Txid(parentTx), borgrec.Txid(parentTx), []uint64{1}
	return &o
}

func TestUnlockIgnoresOtherPushes(t *testing.T) {
	_, t0, o0 := chain(t)
	dev := v2.Devices[0].Child(borgrec.KeyOrg)
	for name, u := range map[string]v2.Unlock{"same": v2.Before(v2.SameSig, v2.UnlockSigners), "junk": v2.Before(v2.OtherSigHash, v2.UnlockSigners)} {
		s := v2.Token(stepOf(t0, o0), dev, v2.In{Tx: t0, Keys: []*ec.PrivateKey{dev}, Unlock: u})
		if _, err := borgrec.CheckStepTx(t0, s); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestWithheldRootToken(t *testing.T) {
	tree, t0, o0 := chain(t)
	r := *o0
	r.Seq, r.Prev, r.Base = 1, borgrec.Txid(t0), borgrec.Txid(t0)
	n := v2.Token(&r, v2.Root.Child(borgrec.KeyOrg),
		v2.In{Tx: t0, Vout: 1, Keys: []*ec.PrivateKey{v2.Root.Child(borgrec.KeyAnchor)}, Unlock: v2.UnlockOne})
	m := v2.NewMem()
	m.Mine(tree, 100)
	m.Mine(t0, 101)
	m.Mine(n, 102)
	if w := borgrec.Walk(m, borgrec.Txid(t0)); w.Tip != borgrec.Txid(n) {
		t.Fatal("setup")
	}
	m.Hide(borgrec.Txid(n))
	if w := borgrec.Walk(m, borgrec.Txid(t0)); w.Status != borgrec.StatusUnverified {
		t.Errorf("a withheld root token: %s", w.Status)
	}
}

func TestFirstTokenRoot(t *testing.T) {
	o := sample()
	o.Sets[borgrec.SetRoll].Root = label("not the empty root")
	if _, err := o.Encode(); verdict(err) != "set" {
		t.Errorf("a first token with a root its add list does not give: %v", err)
	}
}

// A recovery token's record is held to a root token that has a recovery
// key, by the record rule alone.
func TestRecoveryRecordNeedsAKey(t *testing.T) {
	p := &borgrec.Org{Hall: v2.Hall, By: []uint64{borgrec.ByRoot}, Seq: 3}
	tok := &borgrec.Org{Hall: v2.Hall, By: []uint64{borgrec.ByRecovery}, Seq: 4, Prev: [32]byte{1}}
	if err := borgrec.CheckRecoveryToken(p, [32]byte{1}, tok); verdict(err) != "step" {
		t.Fatalf("a recovery token on a root token without a recovery key: %v", err)
	}
	p.Recovery = v2.Recovery.Pub()
	if err := borgrec.CheckRecoveryToken(p, [32]byte{1}, tok); err != nil {
		t.Fatal(err)
	}
}

// A base that names a token of another organization gives no state.
func TestBaseOfAnotherChain(t *testing.T) {
	tree, t0, o0 := chain(t)
	otherTree := v2.ChainTree(v2.Root, 1, "rules-other")
	p0 := *o0
	p0.Origin = borgrec.Outpoint(borgrec.Txid(otherTree), 0)
	other := v2.Token(&p0, v2.Root.Child(borgrec.KeyOrg), v2.In{Tx: otherTree, Keys: []*ec.PrivateKey{v2.Root.Child(borgrec.KeyChain)}, Unlock: v2.UnlockOne})
	anchor := v2.In{Tx: t0, Vout: 1, Keys: []*ec.PrivateKey{v2.Root.Child(borgrec.KeyAnchor)}, Unlock: v2.UnlockOne}
	m := v2.NewMem()
	for i, tx := range []*transaction.Transaction{tree, otherTree, t0, other} {
		m.Mine(tx, uint32(100+i))
	}
	r := *o0
	r.Seq, r.Prev, r.Base = 1, borgrec.Txid(t0), borgrec.Txid(other)
	n := m.Mine(v2.Token(&r, v2.Root.Child(borgrec.KeyOrg), anchor), 104)
	if _, _, err := borgrec.CheckRootTx(t0, t0, n); err != nil {
		t.Fatal(err)
	}
	if _, ok := borgrec.NewFolder(m).After(borgrec.Txid(n)); ok {
		t.Error("a state folded onto a token of another organization")
	}
	if _, ok := borgrec.NewFolder(m).After(borgrec.Txid(t0)); !ok {
		t.Error("setup")
	}
}

// A page opens only under its own organization: hall || origin is the
// additional data.
func TestPageBoundToOrganization(t *testing.T) {
	k := [32]byte{3}
	p := &borgrec.Page{Group: [16]byte{1}, Epoch: 2}
	p.Hall, p.Origin = v2.Hall, [borgrec.OriginLen]byte{4}
	if err := p.Seal(k, []borgrec.IndexEntry{{App: "app", Unit: "u", Key: v2.Root.Pub(), Label: "unit", Added: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Open(k); err != nil {
		t.Fatal(err)
	}
	q := *p
	q.Origin[0] = 5
	if _, err := q.Open(k); err == nil {
		t.Error("a page opened as another organization's")
	}
	q = *p
	q.Hall = "another_hall_qmzkvtwrxp"
	if _, err := q.Open(k); err == nil {
		t.Error("a page opened under another hall")
	}
}

// The groups qualifier is the group and the epoch: 20 bytes, never the
// 16-byte group identifier alone.
func TestGroupsQualifierLength(t *testing.T) {
	for n, want := range map[int]string{16: "qualifier", 19: "qualifier", 20: "ok", 21: "qualifier"} {
		if got := verdict(borgrec.CheckQualifier(borgrec.SetGroups, make([]byte, n))); got != want {
			t.Errorf("%d bytes: %s, want %s", n, got, want)
		}
	}
}
