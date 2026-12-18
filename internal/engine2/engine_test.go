package engine2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/script/interpreter"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/template/p2pkh"
	"github.com/lightwebinc/bcommon/mint"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/readertest"
	"github.com/lightwebinc/borg/internal/state2"
)

// dev is a local chain: the readertest world, mining every broadcast in a
// block of its own, and its hosts holding every carrier submitted.
type dev struct {
	w      *readertest.World
	height uint32
	trees  map[[32]byte]*transaction.Transaction
	sent   int
	fail   error
}

func newDev() *dev {
	return &dev{w: readertest.New(), height: 101, trees: map[[32]byte]*transaction.Transaction{}}
}

func (d *dev) Broadcast(_ context.Context, tx *transaction.Transaction) error {
	if d.fail != nil {
		return d.fail
	}
	d.sent++
	d.w.Mine(tx, d.height)
	d.height++
	d.trees[borgrec.Txid(tx)] = tx
	return nil
}

func (d *dev) Submit(_ context.Context, _ string, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	if d.fail != nil {
		return d.fail
	}
	if tx.LockTime == borgrec.CarrierLockTime && len(sources) == 1 {
		d.w.Publish(tx, sources[0])
	}
	return nil
}

// coins is a funder of P2PKH coins of 100,000 satoshis under one key.
type coins struct {
	k *ec.PrivateKey
	n int
}

func (c *coins) Fee(context.Context) (mint.Input, *script.Script, error) {
	c.n++
	addr, _ := script.NewAddressFromPublicKey(c.k.PubKey(), true)
	lock, _ := p2pkh.Lock(addr)
	src := transaction.NewTransaction()
	id := chainhash.Hash(sha256.Sum256([]byte(fmt.Sprintf("coin %d", c.n))))
	u := script.Script{script.Op0}
	src.AddInput(&transaction.TransactionInput{SourceTXID: &id, SequenceNumber: 0xffffffff, UnlockingScript: &u})
	src.AddOutput(&transaction.TransactionOutput{Satoshis: 100000, LockingScript: lock})
	un, _ := p2pkh.Unlock(c.k, nil)
	return mint.Input{Tx: src, Vout: 0, Unlocker: un}, lock, nil
}

func key(b byte) *ec.PrivateKey {
	k, _ := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{0x40 + b}, 32))
	return k
}

func keys(t *testing.T, b byte) *Keys {
	k, err := FromPrivate(key(b))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

var fees = mint.Fees{SatPerByte: 1, Floor: 20}

func newEngine(t *testing.T, d *dev) *Engine {
	j, err := state2.Open(filepath.Join(t.TempDir(), "spine.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return &Engine{Builder: Builder{Fees: fees, Funder: &coins{k: key(0x50)}}, J: j, Net: d, TreeSize: 4}
}

// run holds every input of tx to the script interpreter and the fee to
// the policy.
func run(t *testing.T, what string, tx *transaction.Transaction) {
	t.Helper()
	for i, in := range tx.Inputs {
		prev := in.SourceTxOutput()
		if prev == nil {
			t.Fatalf("%s: input %d has no source output", what, i)
		}
		if err := interpreter.NewEngine().Execute(interpreter.WithTx(tx, i, prev), interpreter.WithForkID(), interpreter.WithAfterGenesis()); err != nil {
			t.Fatalf("%s: input %d: %v", what, i, err)
		}
	}
	if tx.LockTime == borgrec.CarrierLockTime {
		return
	}
	var in uint64
	for _, i := range tx.Inputs {
		in += i.SourceTxOutput().Satoshis
	}
	fee := in - tx.TotalOutputSatoshis()
	need, _ := fees.For(tx.Size())
	if fee < need {
		t.Fatalf("%s: fee %d under %d", what, fee, need)
	}
	if fee > need+uint64(2*len(tx.Inputs))+20 {
		t.Fatalf("%s: fee %d well over %d", what, fee, need)
	}
}

var perms = []string{"borg/admit/grant", "borg/drop/signer", "borg/revoke/grant"}

type chain struct {
	hall   string
	origin [borgrec.OriginLen]byte
	tx     []*transaction.Transaction
	rec    []*borgrec.Org
	state  [4]borgrec.State
}

func (c *chain) tip() (*transaction.Transaction, *borgrec.Org) {
	return c.tx[len(c.tx)-1], c.rec[len(c.rec)-1]
}

func (c *chain) add(tx *transaction.Transaction, o *borgrec.Org, st [4]borgrec.State) {
	c.tx, c.rec, c.state = append(c.tx, tx), append(c.rec, o), st
}

func grant(ctx context.Context, t *testing.T, e *Engine, c *chain, issuer *Keys, issuerPriv *ec.PrivateKey, subject *ec.PublicKey, n byte) borgrec.Entry {
	t.Helper()
	tree, vout, err := e.NextOutput(ctx, issuer)
	if err != nil {
		t.Fatal(err)
	}
	s := borgrec.GrantSpec{
		Hall: c.hall, Origin: c.origin, Subject: subject, Serial: sha256.Sum256([]byte{n}),
		Revocation: borgrec.Outpoint(borgrec.Txid(tree), vout),
		Values:     map[string]string{"expiry": "2030-01-01T00:00:00Z", "scope": "member"},
		FieldKeys:  map[string][32]byte{}, FieldIVs: map[string][32]byte{}, KeyringIVs: map[string][32]byte{}, Reveal: true,
	}
	for i, f := range borgrec.GrantFieldNames {
		s.FieldKeys[f], s.FieldIVs[f], s.KeyringIVs[f] = sha256.Sum256([]byte{n, byte(i), 1}), sha256.Sum256([]byte{n, byte(i), 2}), sha256.Sum256([]byte{n, byte(i), 3})
	}
	g, err := borgrec.BuildGrant(ctx, issuerPriv, s)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := g.Encode()
	if err != nil {
		t.Fatal(err)
	}
	ctx2 := ctx
	ctr, tr, err := e.Publish(ctx2, c.hall, c.origin, issuer, rec)
	if err != nil {
		t.Fatal(err)
	}
	if borgrec.Txid(tr) != borgrec.Txid(tree) {
		t.Fatal("the carrier did not spend the output the grant named")
	}
	run(t, "grant carrier", ctr)
	cr, err := borgrec.CheckCarrierTx(ctr, tr)
	if err != nil {
		t.Fatalf("grant carrier: %v", err)
	}
	k, ent, ok := cr.Entry()
	if !ok || k != borgrec.SetRoll {
		t.Fatal("a grant carrier commits to the roll")
	}
	return ent
}

const hall = "example_hall_vkqzmtrwxp"

// TestLifecycle builds every token shape on a local chain, holds each to
// the contract (borgrec's checks and the script interpreter), and reads the
// chain back.
func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	root, dev1, dev2, recov := keys(t, 1), keys(t, 2), keys(t, 3), keys(t, 4)

	ctree, err := e.ChainTree(ctx, root, 2)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "chain tree", ctree)
	c := &chain{hall: hall, origin: borgrec.Outpoint(borgrec.Txid(ctree), 0), state: [4]borgrec.State{{}, {}, {}, {}}}

	// seq 0: dev1 a signer, its grant on the roll.
	g1 := grant(ctx, t, e, c, root, key(1), dev1.Identity, 1)
	o := FirstRecord{Hall: hall, Name: "Example", Root: root.Pub(), Recovery: recov.Pub(), Signers: Signers(perms, dev1.Pub()),
		Quorum: 1, Opaque: true, Created: 1798761600, Origin: c.origin}.Org()
	var l Lists
	l.Put(borgrec.SetRoll, g1)
	st := l.Apply(o, c.state)
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "first", first)
	if _, err := borgrec.CheckFirstTx(first); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := e.SendToken(ctx, hall, c.origin, first, ctree); err != nil {
		t.Fatal(err)
	}
	c.add(first, o, st)

	// a step by dev1: a second grant, issued by dev1.
	g2 := grant(ctx, t, e, c, dev1, key(2), dev2.Identity, 2)
	pTx, p := c.tip()
	o = NextStep(pTx, p, Position(p.Signers, dev1.Pub()))
	l = Lists{}
	l.Put(borgrec.SetRoll, g2)
	st = l.Apply(o, c.state)
	step, err := e.Step(ctx, pTx, p, o, dev1)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "step", step)
	if _, err := borgrec.CheckStepTx(pTx, step); err != nil {
		t.Fatalf("step: %v", err)
	}
	if err := e.SendToken(ctx, hall, c.origin, step, pTx); err != nil {
		t.Fatal(err)
	}
	c.add(step, o, st)

	// a root step naming dev2 a signer.
	pTx, p = c.tip()
	o = NextRoot(pTx, p, borgrec.Txid(pTx), borgrec.ByRoot)
	o.Signers, o.Quorum = Signers(perms, dev1.Pub(), dev2.Pub()), 2
	st = Lists{}.Apply(o, c.state)
	rs, err := e.RootStep(ctx, root, root, pTx, p, first, o)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "root step", rs)
	if _, resume, err := borgrec.CheckRootTx(pTx, first, rs); err != nil || resume {
		t.Fatalf("root step: %v %v", resume, err)
	}
	if err := e.SendToken(ctx, hall, c.origin, rs, pTx, first); err != nil {
		t.Fatal(err)
	}
	c.add(rs, o, st)

	// a step signed by both (quorum 2), revoking dev2's grant.
	pTx, p = c.tip()
	o = NextStep(pTx, p, Position(p.Signers, dev1.Pub()), Position(p.Signers, dev2.Pub()))
	l = Lists{}
	l.Drop(borgrec.SetRoll, g2)
	l.Apply(o, c.state)
	ks := []*Keys{dev1, dev2}
	if Position(p.Signers, dev2.Pub()) < Position(p.Signers, dev1.Pub()) {
		ks = []*Keys{dev2, dev1}
	}
	step2, err := e.Step(ctx, pTx, p, o, ks...)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "two-signer step", step2)
	if _, err := borgrec.CheckStepTx(pTx, step2); err != nil {
		t.Fatalf("two-signer step: %v", err)
	}
	if err := e.SendToken(ctx, hall, c.origin, step2, pTx); err != nil {
		t.Fatal(err)
	}
	voided := step2

	// a resume by the root on the root step, keeping the state after it:
	// the two-signer step is voided.
	o = NextRoot(rs, c.rec[2], borgrec.Txid(rs), borgrec.ByRoot)
	st = Lists{}.Apply(o, c.state)
	res, err := e.Resume(ctx, root, root, rs, o)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "resume", res)
	if _, resume, err := borgrec.CheckRootTx(rs, rs, res); err != nil || !resume {
		t.Fatalf("resume: %v %v", resume, err)
	}
	if err := e.SendToken(ctx, hall, c.origin, res, rs); err != nil {
		t.Fatal(err)
	}
	c.add(res, o, st)

	r := d.w.Reader()
	got, err := r.Read(ctx, hall, c.origin)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.Walk.Tip != borgrec.Txid(res) {
		t.Fatalf("read tip %x, want the resume %x", got.Walk.Tip, borgrec.Txid(res))
	}
	for _, id := range got.Walk.Steps {
		if id == borgrec.Txid(voided) {
			t.Fatal("the voided step is still on the walk")
		}
	}

	// recovery on the resume's recovery anchor: from bytes only (a reader
	// waits out the window).
	o = NextRoot(res, c.rec[len(c.rec)-1], borgrec.Txid(res), borgrec.ByRecovery)
	newRoot := keys(t, 5)
	o.Org = newRoot.Pub()
	o.Signers, o.Quorum = nil, 0
	l = Lists{}
	for k := range c.state {
		for _, en := range c.state[k].Entries() {
			l.Drop(borgrec.SetKind(k), en)
		}
	}
	l.Apply(o, c.state)
	rec, err := e.Recovery(ctx, recov, res, o)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "recovery", rec)
	if _, err := borgrec.CheckRecoveryTx(res, rec); err != nil {
		t.Fatalf("recovery: %v", err)
	}

	// close, on the resume.
	cl := CloseRecord(res, c.rec[len(c.rec)-1], c.state)
	ctx3 := ctx
	clTx, err := e.RootStep(ctx3, root, root, res, c.rec[len(c.rec)-1], res, cl)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "close", clTx)
	if _, _, err := borgrec.CheckRootTx(res, res, clTx); err != nil {
		t.Fatalf("close: %v", err)
	}
	if cl.Quorum != 0 || len(cl.Signers) != 0 {
		t.Fatal("close names signers")
	}
	for k := range cl.Sets {
		if cl.Sets[k].Count != 0 {
			t.Fatalf("close leaves set %d with %d", k, cl.Sets[k].Count)
		}
	}

	// the journal holds the spine in order, everything sent.
	if n := len(e.J.Unsent()); n != 0 {
		t.Fatalf("%d unsent", n)
	}
	sp := e.J.Spine(hall, originHex(c.origin))
	if len(sp) != 5 || sp[0].Txid != first.TxID().String() || sp[4].Txid != res.TxID().String() {
		t.Fatalf("spine %v", sp)
	}
}

// TestStepRefusesWrongKeys: a key not at the position `by` names is
// refused before anything is signed.
func TestStepRefusesWrongKeys(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDev())
	root, dev1, other := keys(t, 1), keys(t, 2), keys(t, 9)
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Signers: Signers(perms, dev1.Pub()), Quorum: 1, Created: 1798761600, Origin: origin}.Org()
	Lists{}.Apply(o, [4]borgrec.State{{}, {}, {}, {}})
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	n := NextStep(first, o, 1)
	n.Name = "Y"
	Lists{}.Apply(n, [4]borgrec.State{{}, {}, {}, {}})
	if _, err := e.Step(ctx, first, o, n, other); err == nil {
		t.Fatal("a stranger's key signed a step")
	}
	wrong := *o
	wrong.Origin = borgrec.Outpoint(borgrec.Txid(ctree), 1)
	if _, err := e.First(ctx, root, ctree, 0, &wrong); err == nil {
		t.Fatal("a first token whose origin is not the output spent")
	}
}

// TestResendAfterCrash: a send that fails leaves the transaction built;
// a new engine on the same journal sends the same bytes.
func TestResendAfterCrash(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	dir := t.TempDir()
	j, err := state2.Open(filepath.Join(dir, "spine.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Builder: Builder{Fees: fees, Funder: &coins{k: key(0x50)}}, J: j, Net: d}
	d.fail = errors.New("down")
	tx, err := e.Builder.ChainTree(ctx, keys(t, 1), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.send(ctx, state2.Entry{Kind: state2.KindTree, Issuer: "x"}, tx); err == nil {
		t.Fatal("a send to a network that is down succeeded")
	}
	_ = j.Close()
	j2, err := state2.Open(filepath.Join(dir, "spine.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j2.Close() }()
	if u := j2.Unsent(); len(u) != 1 || u[0].Txid != tx.TxID().String() {
		t.Fatalf("unsent %v", u)
	}
	d.fail = nil
	e2 := &Engine{Builder: e.Builder, J: j2, Net: d}
	if err := e2.Resend(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.trees[borgrec.Txid(tx)]; !ok {
		t.Fatal("the resend did not send the journaled bytes")
	}
	if len(j2.Unsent()) != 0 {
		t.Fatal("still unsent after the resend")
	}
}

// TestTreeReuse: carriers take a tree's outputs in turn, and a new tree
// is minted only when all are used.
func TestTreeReuse(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	e.TreeSize = 2
	iss := keys(t, 7)
	var origin [borgrec.OriginLen]byte
	seen := map[string]bool{}
	trees := map[[32]byte]bool{}
	for i := 0; i < 3; i++ {
		p := borgrec.Policy{Kind: borgrec.KindDefinition, Role: fmt.Sprintf("r%d", i), Permissions: []string{"app/x"}, Created: 1798761600}
		p.Head = borgrec.Head{Hall: hall, Origin: origin, Issuer: iss.Pub()}
		rec, err := p.Encode()
		if err != nil {
			t.Skipf("policy record: %v", err)
		}
		c, tr, err := e.Publish(ctx, hall, origin, iss, rec)
		if err != nil {
			t.Fatal(err)
		}
		at := fmt.Sprintf("%s:%d", tr.TxID(), c.Inputs[0].SourceTxOutIndex)
		if seen[at] {
			t.Fatalf("output %s used twice", at)
		}
		seen[at] = true
		trees[borgrec.Txid(tr)] = true
	}
	if len(trees) != 2 {
		t.Fatalf("%d trees for 3 carriers on trees of 2", len(trees))
	}
}

// TestNoSignerRootStep: a root step on a token with no signers unlocks by
// the root's one-signature branch.
func TestNoSignerRootStep(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDev())
	root := keys(t, 1)
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Created: 1798761600, Origin: origin}.Org()
	empty := [4]borgrec.State{{}, {}, {}, {}}
	Lists{}.Apply(o, empty)
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "first", first)
	n := NextRoot(first, o, borgrec.Txid(first), borgrec.ByRoot)
	Lists{}.Apply(n, empty)
	rs, err := e.RootStep(ctx, root, root, first, o, first, n)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "root step on no signers", rs)
	if _, _, err := borgrec.CheckRootTx(first, first, rs); err != nil {
		t.Fatal(err)
	}
}

// TestNextRootBase: a root token's base is the one named, not its parent.
func TestNextRootBase(t *testing.T) {
	p := FirstRecord{Hall: hall, Name: "X", Root: keys(t, 1).Pub(), Created: 1798761600}.Org()
	parent := transaction.NewTransaction()
	base := [32]byte{7}
	o := NextRoot(parent, p, base, borgrec.ByRoot)
	if o.Base != base || o.Prev != borgrec.Txid(parent) || o.Seq != 1 {
		t.Fatalf("base %x prev %x seq %d", o.Base, o.Prev, o.Seq)
	}
}
