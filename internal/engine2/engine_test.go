package engine2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/script/interpreter"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/template/p2pkh"
	"github.com/bsv-blockchain/go-sdk/wallet"
	"github.com/lightwebinc/bcommon/mint"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/readertest"
	"github.com/lightwebinc/borg/internal/state2"
)

// dev is a local chain: the readertest world, mining every broadcast in a
// block of its own (or, with hold, keeping it in a mempool until mine),
// and its hosts holding every carrier submitted.
type dev struct {
	w       *readertest.World
	height  uint32
	trees   map[[32]byte]*transaction.Transaction // mined
	at      map[[32]byte]uint32
	pool    map[[32]byte]*transaction.Transaction // broadcast, not mined
	spentBy map[string][32]byte                   // outpoint to spender, set by a test
	sent    int
	fail    error
	hold    bool
	// failOnly, when set, fails the broadcast of that one transaction
	failOnly map[[32]byte]error
}

func newDev() *dev {
	return &dev{w: readertest.New(), height: 101, trees: map[[32]byte]*transaction.Transaction{}, at: map[[32]byte]uint32{},
		pool: map[[32]byte]*transaction.Transaction{}, spentBy: map[string][32]byte{}}
}

func (d *dev) Broadcast(_ context.Context, tx *transaction.Transaction) error {
	if d.fail != nil {
		return d.fail
	}
	if err := d.failOnly[borgrec.Txid(tx)]; err != nil {
		return err
	}
	d.sent++
	if d.hold {
		d.pool[borgrec.Txid(tx)] = tx
		return nil
	}
	d.mineOne(tx)
	return nil
}

func (d *dev) mineOne(tx *transaction.Transaction) {
	d.w.Mine(tx, d.height)
	id := borgrec.Txid(tx)
	d.trees[id], d.at[id] = tx, d.height
	delete(d.pool, id)
	d.height++
}

// mine mines the mempool, a block each.
func (d *dev) mine() {
	for _, tx := range d.pool {
		d.mineOne(tx)
	}
}

func (d *dev) tip(context.Context) (uint32, error) { return d.height, nil }

func (d *dev) Submit(_ context.Context, _ string, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	if d.fail != nil {
		return d.fail
	}
	// a token too: the hosts take it only mined (readertest.World.Submit)
	if err := d.w.Submit(tx, sources...); err != nil {
		return fmt.Errorf("%w: %w", ErrRefused, err)
	}
	return nil
}

func (d *dev) Status(_ context.Context, id chainhash.Hash) (TxStatus, error) {
	if _, ok := d.trees[[32]byte(id)]; ok {
		return TxStatus{Known: true, Mined: true, Height: d.at[[32]byte(id)]}, nil
	}
	_, ok := d.pool[[32]byte(id)]
	return TxStatus{Known: ok}, nil
}

func (d *dev) Transaction(_ context.Context, id chainhash.Hash) (*transaction.Transaction, error) {
	if tx, ok := d.trees[[32]byte(id)]; ok {
		return tx, nil
	}
	return d.pool[[32]byte(id)], nil
}

func (d *dev) SpentBy(_ context.Context, id chainhash.Hash, vout uint32) (chainhash.Hash, bool, error) {
	if by, ok := d.spentBy[fmt.Sprintf("%s:%d", id, vout)]; ok {
		return chainhash.Hash(by), true, nil
	}
	for _, m := range []map[[32]byte]*transaction.Transaction{d.trees, d.pool} {
		for txid, tx := range m {
			for _, in := range tx.Inputs {
				if in.SourceTXID != nil && *in.SourceTXID == id && in.SourceTxOutIndex == vout {
					return chainhash.Hash(txid), true, nil
				}
			}
		}
	}
	return chainhash.Hash{}, false, nil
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
	ctr, err := e.PublishOn(ctx, c.hall, c.origin, issuer, rec, tree, vout)
	if err != nil {
		t.Fatal(err)
	}
	tr := tree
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
	st := apply(t, l, o, c.state)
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
	st = apply(t, l, o, c.state)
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
	st = apply(t, Lists{}, o, c.state)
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
	apply(t, l, o, c.state)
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
	st = apply(t, Lists{}, o, c.state)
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
	apply(t, l, o, c.state)
	rec, err := e.Recovery(ctx, recov, res, o)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "recovery", rec)
	if _, err := borgrec.CheckRecoveryTx(res, rec); err != nil {
		t.Fatalf("recovery: %v", err)
	}

	// close, on the resume.
	cl, err := CloseRecord(res, c.rec[len(c.rec)-1], c.state)
	if err != nil {
		t.Fatal(err)
	}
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
	if sp[1].Seq != 1 {
		t.Fatalf("the step has seq %d", sp[1].Seq)
	}
	for i := 1; i < len(sp); i++ {
		if sp[i].Seq < sp[i-1].Seq {
			t.Fatalf("spine out of seq order: %v", sp)
		}
	}
	// mined after the hosts took them: nothing left to send
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(e.J.Unsent()); n != 0 {
		t.Fatalf("%d unsent once mined", n)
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
	apply(t, Lists{}, o, [4]borgrec.State{{}, {}, {}, {}})
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	n := NextStep(first, o, 1)
	var l Lists
	l.Put(borgrec.SetRoll, borgrec.Entry{Commitment: sha256.Sum256([]byte("g")), Qualifier: dev1.Pub()})
	apply(t, l, n, [4]borgrec.State{{}, {}, {}, {}})
	if _, err := e.Step(ctx, first, o, n, dev1); err != nil {
		t.Fatalf("the signer's own step: %v", err)
	}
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

func policy(t *testing.T, issuer *Keys, n int) []byte {
	t.Helper()
	var origin [borgrec.OriginLen]byte
	p := borgrec.Policy{Kind: borgrec.KindDefinition, Role: fmt.Sprintf("r%d", n), Permissions: []string{"a/b/c"}, Created: 1798761600}
	p.Head = borgrec.Head{Hall: hall, Origin: origin, Issuer: issuer.Pub()}
	rec, err := p.Encode()
	if err != nil {
		t.Fatalf("policy record: %v", err)
	}
	return rec
}

// TestTreeReuse: carriers take a tree's funding outputs in turn, never its
// change, and a new tree is minted only when all are used.
func TestTreeReuse(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	e.TreeSize = 2
	iss := keys(t, 7)
	var origin [borgrec.OriginLen]byte
	lock, _ := borgrec.FundingScript(iss.Pub())
	seen := map[string]bool{}
	trees := map[[32]byte]bool{}
	for i := 0; i < 5; i++ {
		c, tr, err := e.Publish(ctx, hall, origin, iss, policy(t, iss, i))
		if err != nil {
			t.Fatal(err)
		}
		v := c.Inputs[0].SourceTxOutIndex
		if !bytes.Equal(*tr.Outputs[v].LockingScript, lock) {
			t.Fatalf("carrier %d spends output %d, not a funding output (the change?)", i, v)
		}
		at := fmt.Sprintf("%s:%d", tr.TxID(), v)
		if seen[at] {
			t.Fatalf("output %s used twice", at)
		}
		seen[at] = true
		trees[borgrec.Txid(tr)] = true
		if _, err := borgrec.CheckCarrierTx(c, tr); err != nil {
			t.Fatalf("carrier %d: %v", i, err)
		}
	}
	if len(trees) != 3 {
		t.Fatalf("%d trees for 5 carriers on trees of 2", len(trees))
	}
}

// TestChangeNeverHandedOut: a tree's change output is neither offered nor
// spendable as a carrier, and a chain tree's change is no origin.
func TestChangeNeverHandedOut(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDev())
	e.TreeSize = 1
	iss := keys(t, 7)
	tree, err := e.FundingTree(ctx, iss, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Outputs) != 2 {
		t.Fatalf("tree has %d outputs, want the funding output and change", len(tree.Outputs))
	}
	if _, err := Carrier(ctx, iss, policy(t, iss, 0), tree, 1); !errors.Is(err, ErrNotFunding) {
		t.Fatalf("a carrier on the change: %v", err)
	}
	if _, err := Carrier(ctx, keys(t, 8), policy(t, keys(t, 8), 0), tree, 0); !errors.Is(err, ErrNotFunding) {
		t.Fatalf("a carrier on another key's tree: %v", err)
	}
	for i := 0; i < 3; i++ {
		tr, v, err := e.NextOutput(ctx, iss)
		if err != nil {
			t.Fatal(err)
		}
		if v != 0 {
			t.Fatalf("NextOutput offered output %d of %s, a change output", v, tr.TxID())
		}
	}
	root := keys(t, 1)
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Created: 1798761600, Origin: borgrec.Outpoint(borgrec.Txid(ctree), 1)}.Org()
	if _, err := e.First(ctx, root, ctree, 1, o); !errors.Is(err, ErrNotFunding) {
		t.Fatalf("a first token on the chain tree's change: %v", err)
	}
}

// TestReserve: reservations made at once never collide, PublishOn takes
// exactly the reserved output, and an output is reserved once.
func TestReserve(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDev())
	e.TreeSize = 3
	iss := keys(t, 7)
	type got struct {
		tree *transaction.Transaction
		vout uint32
		err  error
	}
	out := make(chan got, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr, v, err := e.NextOutput(ctx, iss)
			out <- got{tr, v, err}
		}()
	}
	wg.Wait()
	close(out)
	seen := map[string]bool{}
	var one got
	for g := range out {
		if g.err != nil {
			t.Fatal(g.err)
		}
		at := fmt.Sprintf("%s:%d", g.tree.TxID(), g.vout)
		if seen[at] {
			t.Fatalf("%s reserved twice", at)
		}
		seen[at] = true
		one = g
	}
	c, err := e.PublishOn(ctx, hall, [borgrec.OriginLen]byte{}, iss, policy(t, iss, 1), one.tree, one.vout)
	if err != nil {
		t.Fatal(err)
	}
	if c.Inputs[0].SourceTxOutIndex != one.vout || *c.Inputs[0].SourceTXID != *one.tree.TxID() {
		t.Fatal("PublishOn spent another output than the one reserved")
	}
	if _, err := e.PublishOn(ctx, hall, [borgrec.OriginLen]byte{}, iss, policy(t, iss, 2), one.tree, one.vout); !errors.Is(err, ErrNotReserved) {
		t.Fatalf("a second carrier on one reservation: %v", err)
	}
	if err := e.J.Reserve(hex.EncodeToString(iss.Pub()), one.tree.TxID().String(), one.vout); err == nil {
		t.Fatal("an output a carrier spends was reserved again")
	}
}

// refusing is a network that refuses some transactions for good.
type refusing struct {
	*dev
	refuse     map[string]bool // broadcasts refused for good
	hostRefuse map[string]bool // submissions refused for good
	subs       map[string]int
}

// Broadcast refuses what refuse names, and anything already mined (its
// inputs are spent), as a node does.
func (r *refusing) Broadcast(ctx context.Context, tx *transaction.Transaction) error {
	if r.refuse[tx.TxID().String()] {
		return fmt.Errorf("double spend: %w", ErrRefused)
	}
	if _, ok := r.trees[borgrec.Txid(tx)]; ok {
		return fmt.Errorf("inputs spent: %w", ErrRefused)
	}
	return r.dev.Broadcast(ctx, tx)
}

func (r *refusing) Submit(ctx context.Context, h string, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	r.subs[tx.TxID().String()] = len(sources)
	if r.hostRefuse[tx.TxID().String()] {
		return fmt.Errorf("host: refused: %w", ErrRefused)
	}
	return r.dev.Submit(ctx, h, tx, sources...)
}

// TestResendVoidsRefusedAndKeepsSources: an entry refused for good is made
// void with a notice and the rest still go; a token goes again with the
// sources journaled beside it.
func TestResendVoidsRefusedAndKeepsSources(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	dir := t.TempDir()
	j, err := state2.Open(filepath.Join(dir, "spine.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	var notes []Notice
	e := &Engine{Builder: Builder{Fees: fees, Funder: &coins{k: key(0x50)}}, J: j, Net: d, Notify: func(n Notice) { notes = append(notes, n) }}
	root := keys(t, 1)
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Created: 1798761600, Origin: origin}.Org()
	apply(t, Lists{}, o, [4]borgrec.State{{}, {}, {}, {}})
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	bad, err := e.Builder.ChainTree(ctx, keys(t, 9), 1)
	if err != nil {
		t.Fatal(err)
	}
	d.fail = errors.New("down")
	if err := e.send(ctx, state2.Entry{Kind: state2.KindTree, Issuer: "x"}, bad); err == nil {
		t.Fatal("sent while down")
	}
	if err := e.SendToken(ctx, hall, origin, first, ctree); err == nil {
		t.Fatal("sent while down")
	}
	d.fail = nil
	r := &refusing{dev: d, refuse: map[string]bool{bad.TxID().String(): true}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
	e.Net = r
	// another transaction spends bad's fee input on the chain
	d.spentBy[fmt.Sprintf("%s:%d", bad.Inputs[0].SourceTXID, bad.Inputs[0].SourceTxOutIndex)] = [32]byte{9}
	if err := e.Resend(ctx); !errors.Is(err, ErrRefused) {
		t.Fatalf("resend: %v, want the refusal reported", err)
	}
	if len(notes) != 1 || notes[0].Txid != bad.TxID().String() {
		t.Fatalf("notices %v", notes)
	}
	if en, _, _ := j.Get(bad.TxID().String()); en.Status != state2.Void || en.Note == "" {
		t.Fatalf("refused entry %+v", en)
	}
	if en, _, _ := j.Get(first.TxID().String()); en.Status != state2.Sent {
		t.Fatalf("the token after the refused entry: %+v", en)
	}
	if r.subs[first.TxID().String()] != 1 {
		t.Fatalf("the token went to the hosts with %d sources, want its chain tree", r.subs[first.TxID().String()])
	}
	if len(j.Unsent()) != 0 {
		t.Fatal("unsent left")
	}
}

// counting is a wallet that counts its signatures.
type counting struct {
	Signer
	n int
}

func (c *counting) CreateSignature(ctx context.Context, args wallet.CreateSignatureArgs, o string) (*wallet.CreateSignatureResult, error) {
	c.n++
	return c.Signer.CreateSignature(ctx, args, o)
}

// TestSignsOnce: each borg input is signed once per key, however many
// passes the fee takes, plus one field signature per token.
func TestSignsOnce(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDev())
	e.Fees = mint.Fees{SatPerByte: 1, Floor: 1}
	rk := keys(t, 1)
	cw := &counting{Signer: rk.W}
	root := &Keys{W: cw, Originator: "t", Identity: rk.Identity}
	d1, d2 := keys(t, 2), keys(t, 3)
	c1, c2 := &counting{Signer: d1.W}, &counting{Signer: d2.W}
	k1 := &Keys{W: c1, Originator: "t", Identity: d1.Identity}
	k2 := &Keys{W: c2, Originator: "t", Identity: d2.Identity}
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	cw.n = 0
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Signers: Signers(perms, k1.Pub(), k2.Pub()), Quorum: 2, Created: 1798761600, Origin: origin}.Org()
	st := apply(t, Lists{}, o, [4]borgrec.State{{}, {}, {}, {}})
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	if cw.n != 2 {
		t.Fatalf("first: %d root signatures, want 2 (input and field)", cw.n)
	}
	n := NextStep(first, o, 1, 2)
	g := borgrec.Entry{Commitment: sha256.Sum256([]byte("g")), Qualifier: k1.Pub()}
	var l Lists
	l.Put(borgrec.SetRoll, g)
	apply(t, l, n, st)
	ks := []*Keys{k1, k2}
	if Position(o.Signers, k1.Pub()) != 1 {
		ks = []*Keys{k2, k1}
	}
	step, err := e.Step(ctx, first, o, n, ks...)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "step", step)
	first1, second := c1.n, c2.n
	if ks[0] == k2 {
		first1, second = c2.n, c1.n
	}
	if first1 != 2 || second != 1 {
		t.Fatalf("step: %d and %d signatures, want 2 (input, field) and 1", first1, second)
	}
}

// TestRefusedBeforeSigning: a step the contract would halt on (too few
// signers for the quorum, a change no signer may make, lists that do not
// fold) is refused with no signature made.
func TestRefusedBeforeSigning(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDev())
	root := keys(t, 1)
	d1, d2 := keys(t, 2), keys(t, 3)
	c1 := &counting{Signer: d1.W}
	k1 := &Keys{W: c1, Originator: "t", Identity: d1.Identity}
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Signers: Signers([]string{"borg/drop/signer"}, k1.Pub(), d2.Pub()), Quorum: 2, Created: 1798761600, Origin: origin}.Org()
	st := apply(t, Lists{}, o, [4]borgrec.State{{}, {}, {}, {}})
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	g := borgrec.Entry{Commitment: sha256.Sum256([]byte("g")), Qualifier: k1.Pub()}
	p1 := Position(o.Signers, k1.Pub())

	// quorum 2, one signer
	n := NextStep(first, o, p1)
	var l Lists
	l.Put(borgrec.SetRoll, g)
	apply(t, l, n, st)
	if _, err := e.Step(ctx, first, o, n, k1); err == nil {
		t.Fatal("a step under quorum")
	}
	// both sign, but neither may admit a grant
	p2 := Position(o.Signers, d2.Pub())
	n = NextStep(first, o, p1, p2)
	apply(t, l, n, st)
	ks := []*Keys{k1, d2}
	if p2 < p1 {
		ks = []*Keys{d2, k1}
	}
	if _, err := e.Step(ctx, first, o, n, ks...); err == nil {
		t.Fatal("a change no signer may make")
	}
	if c1.n != 0 {
		t.Fatalf("%d signatures made before refusing", c1.n)
	}
	// lists that do not fold
	var bad Lists
	bad.Drop(borgrec.SetRoll, g)
	if _, err := bad.Apply(NextStep(first, o, p1), st); !errors.Is(err, ErrLists) {
		t.Fatalf("removing an entry not held: %v", err)
	}
	var wrong Lists
	wrong.Put(borgrec.SetGroups, g)
	if _, err := wrong.Apply(NextStep(first, o, p1), st); !errors.Is(err, ErrLists) {
		t.Fatalf("an entry of the wrong form: %v", err)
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
	apply(t, Lists{}, o, empty)
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "first", first)
	n := NextRoot(first, o, borgrec.Txid(first), borgrec.ByRoot)
	apply(t, Lists{}, n, empty)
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

func apply(t *testing.T, l Lists, o *borgrec.Org, st [4]borgrec.State) [4]borgrec.State {
	t.Helper()
	after, err := l.Apply(o, st)
	if err != nil {
		t.Fatal(err)
	}
	return after
}

// firstToken is a chain tree and its first token, built and not sent.
func firstToken(ctx context.Context, t *testing.T, e *Engine) (*transaction.Transaction, *transaction.Transaction, [borgrec.OriginLen]byte) {
	t.Helper()
	root := keys(t, 1)
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Created: 1798761600, Origin: origin}.Org()
	apply(t, Lists{}, o, [4]borgrec.State{{}, {}, {}, {}})
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	return ctree, first, origin
}

// TestHostRefusalNeverVoidsBroadcast: the network takes a token and the
// hosts refuse it for good: the token stays (sent, with a note and a
// notice), never void.
func TestHostRefusalNeverVoidsBroadcast(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	ctree, first, origin := firstToken(ctx, t, e)
	e.Net = &refusing{dev: d, refuse: map[string]bool{}, hostRefuse: map[string]bool{first.TxID().String(): true}, subs: map[string]int{}}
	if err := e.SendToken(ctx, hall, origin, first, ctree); err != nil {
		t.Fatalf("a host refusal failed the send: %v", err)
	}
	en, _, _ := e.J.Get(first.TxID().String())
	if en.Status != state2.Sent || en.Note == "" {
		t.Fatalf("entry %+v, want sent with a note", en)
	}
	if len(notes) != 1 || !notes[0].Hosts {
		t.Fatalf("notices %v, want one host notice", notes)
	}
	if _, ok := d.trees[borgrec.Txid(first)]; !ok {
		t.Fatal("the token was not broadcast")
	}
}

// TestResendOfMinedToken: the network took a token and the process died
// before the journal said so; the resend's broadcast is refused (its
// inputs are spent) and the network knows the txid, so it is not void.
func TestResendOfMinedToken(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	ctree, first, origin := firstToken(ctx, t, e)
	if err := e.J.Add(state2.Entry{Kind: state2.KindToken, Hall: hall, Origin: originHex(origin), Sources: hexes([]*transaction.Transaction{ctree})}, first); err != nil {
		t.Fatal(err)
	}
	if err := d.Broadcast(ctx, first); err != nil { // the crash: sent, not marked
		t.Fatal(err)
	}
	r := &refusing{dev: d, refuse: map[string]bool{}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
	e.Net = r
	if err := e.Resend(ctx); err != nil {
		t.Fatalf("resend of a mined token: %v", err)
	}
	en, _, _ := e.J.Get(first.TxID().String())
	if en.Status != state2.Sent {
		t.Fatalf("entry %+v, want sent", en)
	}
	if len(notes) != 0 {
		t.Fatalf("notices %v for a token the chain has", notes)
	}
	if r.subs[first.TxID().String()] != 1 {
		t.Fatal("the hosts did not get the mined token")
	}
}

// TestBroadcastThenHostsDown: the network takes a token and the hosts are
// down: the next resend goes to the hosts only, never to the network.
func TestBroadcastThenHostsDown(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	ctree, first, origin := firstToken(ctx, t, e)
	down := &hostsDown{dev: d}
	e.Net = down
	if err := e.SendToken(ctx, hall, origin, first, ctree); err == nil {
		t.Fatal("hosts down, and the send succeeded")
	}
	if en, _, _ := e.J.Get(first.TxID().String()); en.Status != state2.Broadcast {
		t.Fatalf("entry %+v, want broadcast", en)
	}
	e.Net = d
	before := d.sent
	if err := e.Resend(ctx); err != nil {
		t.Fatal(err)
	}
	if d.sent != before {
		t.Fatal("the resend broadcast a token the network had")
	}
	if en, _, _ := e.J.Get(first.TxID().String()); en.Status != state2.Sent {
		t.Fatalf("entry %+v, want sent", en)
	}
}

// TestTokenWaitsForItsBlock (lab drill D9): the network takes a token and
// it is not mined yet. The hosts want a token with its own proof and
// refuse it unproven as beef (readertest.World.Submit holds the fake to
// that, as a refusal for good), so the engine holds it back: ErrUnmined,
// broadcast and not void, and the hosts get it on the resend after its
// block.
func TestTokenWaitsForItsBlock(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	ctree, first, origin := firstToken(ctx, t, e)
	d.hold = true
	if err := e.SendToken(ctx, hall, origin, first, ctree); !errors.Is(err, ErrUnmined) {
		t.Fatalf("an unmined token: %v, want ErrUnmined", err)
	}
	if en, _, _ := e.J.Get(first.TxID().String()); en.Status != state2.Broadcast || en.Hosted {
		t.Fatalf("entry %+v, want broadcast, not hosted", en)
	}
	if err := e.Resend(ctx); !errors.Is(err, ErrUnmined) {
		t.Fatalf("resend before the block: %v, want ErrUnmined", err)
	}
	d.mine()
	if err := e.Resend(ctx); err != nil {
		t.Fatalf("resend after the block: %v", err)
	}
	if en, _, _ := e.J.Get(first.TxID().String()); en.Status != state2.Sent || en.Note != "" {
		t.Fatalf("entry %+v, want sent with no note", en)
	}
	if len(notes) != 0 {
		t.Fatalf("notices %v", notes)
	}
}

type hostsDown struct{ *dev }

func (h *hostsDown) Submit(context.Context, string, *transaction.Transaction, ...*transaction.Transaction) error {
	return errors.New("hosts down")
}

// TestRelease: a released output is offered again; a taken one cannot be
// released; no template stays on a built transaction.
func TestRelease(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDev())
	iss := keys(t, 7)
	tr, v, err := e.NextOutput(ctx, iss)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Release(tr, v, "grant abandoned"); err != nil {
		t.Fatal(err)
	}
	tr2, v2, err := e.NextOutput(ctx, iss)
	if err != nil {
		t.Fatal(err)
	}
	if borgrec.Txid(tr2) != borgrec.Txid(tr) || v2 != v {
		t.Fatalf("released %s:%d, then offered %s:%d", tr.TxID(), v, tr2.TxID(), v2)
	}
	if _, err := e.PublishOn(ctx, hall, [borgrec.OriginLen]byte{}, iss, policy(t, iss, 1), tr2, v2); err != nil {
		t.Fatal(err)
	}
	if err := e.Release(tr2, v2, "late"); err == nil {
		t.Fatal("released an output a carrier took")
	}
	_, first, _ := firstToken(ctx, t, e)
	for i, in := range first.Inputs {
		if in.UnlockingScriptTemplate != nil {
			t.Fatalf("input %d keeps a template", i)
		}
	}
}

// TestVoidOnlyOnProvenConflict: a refused broadcast the chain does not
// know stays to be sent while nothing spends its inputs; once another
// transaction spends one, it is void; a later confirmation that finds it
// mined undoes the void.
func TestVoidOnlyOnProvenConflict(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	ctree, first, origin := firstToken(ctx, t, e)
	r := &refusing{dev: d, refuse: map[string]bool{first.TxID().String(): true}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
	e.Net = r
	if err := e.SendToken(ctx, hall, origin, first, ctree); !errors.Is(err, ErrRefused) {
		t.Fatalf("send: %v", err)
	}
	if en, _, _ := e.J.Get(first.TxID().String()); en.Status != state2.Built {
		t.Fatalf("refused with no conflict: %+v, want built", en)
	}
	fee := first.Inputs[len(first.Inputs)-1]
	d.spentBy[fmt.Sprintf("%s:%d", fee.SourceTXID, fee.SourceTxOutIndex)] = [32]byte{7}
	if err := e.Resend(ctx); !errors.Is(err, ErrRefused) {
		t.Fatalf("resend: %v", err)
	}
	if en, _, _ := e.J.Get(first.TxID().String()); en.Status != state2.Void {
		t.Fatalf("refused with a conflict: %+v, want void", en)
	}
	// it was mined after all (the conflict answer was wrong)
	d.mineOne(first)
	n, err := e.Confirm(ctx)
	if err != nil || n == 0 {
		t.Fatalf("confirm: %d %v", n, err)
	}
	if en, _, _ := e.J.Get(first.TxID().String()); en.Status != state2.Mined || en.Height == 0 {
		t.Fatalf("after confirm: %+v, want mined", en)
	}
	found := false
	for _, n := range notes {
		found = found || (n.What == "unvoid" && n.Txid == first.TxID().String())
	}
	if !found {
		t.Fatalf("no unvoid notice: %v", notes)
	}
}

// TestConfirmAndRebroadcast: the pass marks mined with heights; a
// broadcast the mempool dropped is sent again after RebroadcastAfter
// blocks, not before.
func TestConfirmAndRebroadcast(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	d.hold = true
	e := newEngine(t, d)
	e.Tip, e.RebroadcastAfter = d.tip, 3
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	tree, err := e.ChainTree(ctx, keys(t, 1), 1)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := e.Confirm(ctx); err != nil || n != 0 {
		t.Fatalf("confirm before mining: %d %v", n, err)
	}
	delete(d.pool, borgrec.Txid(tree)) // evicted
	sent := d.sent
	d.height += 2
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if d.sent != sent {
		t.Fatal("rebroadcast before RebroadcastAfter blocks")
	}
	d.height++
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if d.sent != sent+1 {
		t.Fatal("no rebroadcast after eviction")
	}
	if len(notes) != 1 || notes[0].What != "rebroadcast" {
		t.Fatalf("notices %v", notes)
	}
	// dropped again at once: the clock restarted at the rebroadcast
	delete(d.pool, borgrec.Txid(tree))
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if d.sent != sent+1 {
		t.Fatal("rebroadcast again before RebroadcastAfter blocks from the last")
	}
	d.pool[borgrec.Txid(tree)] = tree
	d.mine()
	if n, err := e.Confirm(ctx); err != nil || n != 1 {
		t.Fatalf("confirm after mining: %d %v", n, err)
	}
	en, _, _ := e.J.Get(tree.TxID().String())
	if en.Status != state2.Mined || en.Height != d.at[borgrec.Txid(tree)] {
		t.Fatalf("%+v", en)
	}
	if len(e.J.Unconfirmed(0)) != 0 {
		t.Fatal("still unconfirmed")
	}
}

// TestCarrierWaitsForItsTree: a carrier whose tree is not yet sent is
// held at built (the hosts would refuse it for a parent they have not
// seen), and goes once the tree has.
func TestCarrierWaitsForItsTree(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	iss := keys(t, 7)
	tree, err := e.FundingTree(ctx, iss, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.J.Add(state2.Entry{Kind: state2.KindTree, Issuer: hex.EncodeToString(iss.Pub())}, tree); err != nil {
		t.Fatal(err)
	}
	tr, v, err := e.NextOutput(ctx, iss)
	if err != nil {
		t.Fatal(err)
	}
	if borgrec.Txid(tr) != borgrec.Txid(tree) {
		t.Fatal("not the journaled tree")
	}
	c, err := e.PublishOn(ctx, hall, [borgrec.OriginLen]byte{}, iss, policy(t, iss, 1), tr, v)
	if !errors.Is(err, ErrPending) {
		t.Fatalf("carrier on an unsent tree: %v", err)
	}
	if en, _, _ := e.J.Get(c.TxID().String()); en.Status != state2.Built {
		t.Fatalf("carrier %+v, want built", en)
	}
	if err := e.Resend(ctx); err != nil {
		t.Fatal(err)
	}
	if en, _, _ := e.J.Get(c.TxID().String()); en.Status != state2.Sent {
		t.Fatalf("carrier after its tree went: %+v", en)
	}
}

// TestConfirmUnvoidsKnown: a void entry the network turns out to hold (in
// the mempool) is back to broadcast.
func TestConfirmUnvoidsKnown(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	d.hold = true
	e := newEngine(t, d)
	tree, err := e.ChainTree(ctx, keys(t, 1), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.J.MarkNote(tree.TxID().String(), state2.Void, 0, "wrong"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if en, _, _ := e.J.Get(tree.TxID().String()); en.Status != state2.Broadcast {
		t.Fatalf("%+v, want broadcast", en)
	}
}

// TestCarrierOnVoidTree: a carrier whose tree is void is void too, its
// reservation given back, with a notice; what follows still goes.
func TestCarrierOnVoidTree(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	iss := keys(t, 7)
	tree, err := e.FundingTree(ctx, iss, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.J.Add(state2.Entry{Kind: state2.KindTree, Issuer: hex.EncodeToString(iss.Pub())}, tree); err != nil {
		t.Fatal(err)
	}
	if err := e.J.Reserve(hex.EncodeToString(iss.Pub()), tree.TxID().String(), 0); err != nil {
		t.Fatal(err)
	}
	// the tree is void after the reservation
	if err := e.J.MarkVoid(tree.TxID().String(), "x", 0); err != nil {
		t.Fatal(err)
	}
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	c, err := e.PublishOn(ctx, hall, [borgrec.OriginLen]byte{}, iss, policy(t, iss, 1), tree, 0)
	if !errors.Is(err, ErrTreeVoid) {
		t.Fatalf("carrier on a void tree: %v", err)
	}
	if en, _, _ := e.J.Get(c.TxID().String()); en.Status != state2.Void {
		t.Fatalf("carrier %+v, want void", en)
	}
	if en, _, _ := e.J.Get(state2.ReserveID(tree.TxID().String(), 0)); en.Status != state2.Void {
		t.Fatalf("reservation %+v, want void", en)
	}
	if len(notes) != 1 || notes[0].What != "void" {
		t.Fatalf("notices %v", notes)
	}
	later, err := e.Builder.ChainTree(ctx, keys(t, 2), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.J.Add(state2.Entry{Kind: state2.KindTree, Issuer: "y"}, later); err != nil {
		t.Fatal(err)
	}
	if err := e.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if en, _, _ := e.J.Get(later.TxID().String()); en.Status != state2.Sent {
		t.Fatalf("the entry after the pending carrier: %+v", en)
	}
}

// TestAdoptTwin: a twin of our token (the same spend, its unlock encoded
// another way) is mined and ours refused: the twin is adopted as that
// entry, ours void, not the chain's history lost.
func TestAdoptTwin(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	e.Tip = d.tip
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	ctree, first, origin := firstToken(ctx, t, e)
	twin, err := transaction.NewTransactionFromHex(first.Hex())
	if err != nil {
		t.Fatal(err)
	}
	b := twin.Inputs[0].UnlockingScript.Bytes()
	if b[0] == 0 || b[0] > 75 {
		t.Fatalf("unlock starts %x", b[0])
	}
	re := append([]byte{0x4c}, b...) // the same push as OP_PUSHDATA1
	twin.Inputs[0].UnlockingScript = script.NewFromBytes(re)
	if twin.TxID().String() == first.TxID().String() {
		t.Fatal("twin has our txid")
	}
	d.mineOne(twin)
	e.Net = &refusing{dev: d, refuse: map[string]bool{first.TxID().String(): true}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
	_ = e.SendToken(ctx, hall, origin, first, ctree)
	if en, _, _ := e.J.Get(first.TxID().String()); en.Status != state2.Void {
		t.Fatalf("ours %+v, want void", en)
	}
	en, _, ok := e.J.Get(twin.TxID().String())
	if !ok || en.Status != state2.Mined || !en.Hosted || en.Kind != state2.KindToken || en.Origin != originHex(origin) {
		t.Fatalf("twin %+v, want adopted, mined", en)
	}
	if len(notes) == 0 || notes[len(notes)-1].What != "adopt" || notes[len(notes)-1].Twin != twin.TxID().String() {
		t.Fatalf("notices %v", notes)
	}
	// a stranger's spend of the same outpoints is no twin
	other, _ := transaction.NewTransactionFromHex(first.Hex())
	other.Outputs[0].Satoshis++
	if sameEffects(first, other) {
		t.Fatal("different outputs taken for a twin")
	}
}

// TestConfirmVoidsProvenConflictFirst: an evicted entry whose input the
// chain shows spent elsewhere is void, not sent again.
func TestConfirmVoidsProvenConflictFirst(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	d.hold = true
	e := newEngine(t, d)
	e.Tip, e.RebroadcastAfter = d.tip, 1
	tree, err := e.ChainTree(ctx, keys(t, 1), 1)
	if err != nil {
		t.Fatal(err)
	}
	delete(d.pool, borgrec.Txid(tree))
	in := tree.Inputs[0]
	d.spentBy[fmt.Sprintf("%s:%d", in.SourceTXID, in.SourceTxOutIndex)] = [32]byte{9}
	sent := d.sent
	d.height += 2
	if _, err := e.Confirm(ctx); !errors.Is(err, ErrRefused) {
		t.Fatalf("confirm: %v, want the void reported", err)
	}
	if d.sent != sent {
		t.Fatal("rebroadcast a proven conflict")
	}
	if en, _, _ := e.J.Get(tree.TxID().String()); en.Status != state2.Void || en.VoidAt != d.height {
		t.Fatalf("%+v, want void at %d", en, d.height)
	}
}

// TestNoTipNoClock: with the tip down no broadcast time is recorded; the
// next pass with a tip starts the clock.
func TestNoTipNoClock(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	d.hold = true
	e := newEngine(t, d)
	e.Tip = func(context.Context) (uint32, error) { return 0, errors.New("down") }
	tree, err := e.ChainTree(ctx, keys(t, 1), 1)
	if err != nil {
		t.Fatal(err)
	}
	if en, _, _ := e.J.Get(tree.TxID().String()); en.At != 0 {
		t.Fatalf("%+v, want no At", en)
	}
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if en, _, _ := e.J.Get(tree.TxID().String()); en.At != 0 {
		t.Fatalf("%+v, want no At without a tip", en)
	}
	e.Tip = d.tip
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if en, _, _ := e.J.Get(tree.TxID().String()); en.At != d.height {
		t.Fatalf("%+v, want At %d", en, d.height)
	}
}

// TestVoidAgesOut: a void entry is asked about until its void is
// VoidAge blocks old.
func TestVoidAgesOut(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	tree, err := e.ChainTree(ctx, keys(t, 1), 1)
	if err != nil {
		t.Fatal(err)
	}
	id := tree.TxID().String()
	if err := e.J.Mark(id, state2.Broadcast, 0); err != nil {
		t.Fatal(err)
	}
	if err := e.J.MarkVoid(id, "x", 200); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tip  uint32
		want int
	}{{0, 1}, {200 + state2.VoidAge - 1, 1}, {200 + state2.VoidAge, 0}} {
		if n := len(e.J.Unconfirmed(c.tip)); n != c.want {
			t.Fatalf("tip %d: %d unconfirmed, want %d", c.tip, n, c.want)
		}
	}
	// voided with no tip known: kept, there is no age to go by
	t2, err := e.ChainTree(ctx, keys(t, 2), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.J.MarkVoid(t2.TxID().String(), "y", 0); err != nil {
		t.Fatal(err)
	}
	if n := len(e.J.Unconfirmed(10000)); n != 1 {
		t.Fatalf("void with no height aged out: %d", n)
	}
}

// TestResendPastAPendingCarrier: a carrier waiting on a tree the network
// will not take yet (refused, nothing proves it dead) does not hold back
// what follows it.
func TestResendPastAPendingCarrier(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	iss := keys(t, 7)
	tree, err := e.FundingTree(ctx, iss, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.J.Add(state2.Entry{Kind: state2.KindTree, Issuer: hex.EncodeToString(iss.Pub())}, tree); err != nil {
		t.Fatal(err)
	}
	if err := e.J.Reserve(hex.EncodeToString(iss.Pub()), tree.TxID().String(), 0); err != nil {
		t.Fatal(err)
	}
	e.Net = &refusing{dev: d, refuse: map[string]bool{tree.TxID().String(): true}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
	c, err := e.PublishOn(ctx, hall, [borgrec.OriginLen]byte{}, iss, policy(t, iss, 1), tree, 0)
	if !errors.Is(err, ErrPending) {
		t.Fatalf("carrier on a refused tree: %v", err)
	}
	later, err := e.Builder.ChainTree(ctx, keys(t, 2), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.J.Add(state2.Entry{Kind: state2.KindTree, Issuer: "y"}, later); err != nil {
		t.Fatal(err)
	}
	if err := e.Resend(ctx); !errors.Is(err, ErrPending) || !errors.Is(err, ErrNotDead) {
		t.Fatalf("resend: %v, want the refused tree and pending carrier reported", err)
	}
	if en, _, _ := e.J.Get(c.TxID().String()); en.Status != state2.Built {
		t.Fatalf("carrier %+v, want built", en)
	}
	if en, _, _ := e.J.Get(later.TxID().String()); en.Status != state2.Sent {
		t.Fatalf("the entry after the pending carrier: %+v", en)
	}
}

// adoptChain is a first token with one signer, a step on it, both
// journaled and unsent, and a twin of the first token mined, the first
// refused: what Resend adopts.
func adoptChain(ctx context.Context, t *testing.T, d *dev, e *Engine) (first, twin, step *transaction.Transaction, rebuild Rebuilder) {
	t.Helper()
	root, dev1 := keys(t, 1), keys(t, 2)
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Signers: Signers(perms, dev1.Pub()), Quorum: 1, Created: 1798761600, Origin: origin}.Org()
	apply(t, Lists{}, o, [4]borgrec.State{{}, {}, {}, {}})
	if first, err = e.First(ctx, root, ctree, 0, o); err != nil {
		t.Fatal(err)
	}
	var l Lists
	l.Put(borgrec.SetRoll, borgrec.Entry{Commitment: sha256.Sum256([]byte("g")), Qualifier: dev1.Pub()})
	stepOn := func(ctx context.Context, parent *transaction.Transaction) (*transaction.Transaction, error) {
		n := NextStep(parent, o, 1)
		apply(t, l, n, [4]borgrec.State{{}, {}, {}, {}})
		return e.Step(ctx, parent, o, n, dev1)
	}
	if step, err = stepOn(ctx, first); err != nil {
		t.Fatal(err)
	}
	if twin, err = transaction.NewTransactionFromHex(first.Hex()); err != nil {
		t.Fatal(err)
	}
	b := twin.Inputs[0].UnlockingScript.Bytes()
	twin.Inputs[0].UnlockingScript = script.NewFromBytes(append([]byte{0x4c}, b...))
	d.mineOne(twin)
	for _, x := range []*transaction.Transaction{first, step} {
		src := ctree
		if x == step {
			src = first
		}
		if err := e.J.Add(state2.Entry{Kind: state2.KindToken, Hall: hall, Origin: originHex(origin), Seq: seqOf(state2.KindToken, x), Sources: hexes([]*transaction.Transaction{src})}, x); err != nil {
			t.Fatal(err)
		}
	}
	rebuild = func(ctx context.Context, _ state2.Entry, old *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
		parent := parents[*old.Inputs[0].SourceTXID]
		tx, err := stepOn(ctx, parent)
		return tx, []*transaction.Transaction{parent}, err
	}
	return first, twin, step, rebuild
}

// TestAdoptRebuildsSuccessor: the step built on a token whose twin is
// mined is rebuilt on the twin (spec 5.2) and sent; the twin, mined,
// still goes to the hosts; the spine is the twin then the new step.
func TestAdoptRebuildsSuccessor(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	first, twin, step, rebuild := adoptChain(ctx, t, d, e)
	var built *transaction.Transaction
	e.Rebuild = func(ctx context.Context, old state2.Entry, oldTx *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
		tx, srcs, err := rebuild(ctx, old, oldTx, parents)
		built = tx
		return tx, srcs, err
	}
	r := &refusing{dev: d, refuse: map[string]bool{first.TxID().String(): true}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
	e.Net = r
	if err := e.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if en, _, _ := e.J.Get(twin.TxID().String()); en.Status != state2.Mined || !en.Hosted {
		t.Fatalf("twin %+v, want mined and hosted", en)
	}
	if _, ok := r.subs[twin.TxID().String()]; !ok {
		t.Fatal("the mined twin never went to the hosts")
	}
	old, _, _ := e.J.Get(step.TxID().String())
	if old.Status != state2.Void {
		t.Fatalf("old step %+v, want void", old)
	}
	var nid string
	for _, n := range notes {
		if n.What == "rebuild" && n.Txid == step.TxID().String() {
			nid = n.Twin
		}
	}
	nw, ntx, ok := e.J.Get(nid)
	if !ok || nw.Status != state2.Sent || nw.Seq != 1 || !spends(ntx, twin.TxID().String()) {
		t.Fatalf("rebuilt step %+v, want sent on the twin", nw)
	}
	run(t, "rebuilt", built)
	sp := e.J.Spine(hall, old.Origin)
	if len(sp) != 2 || sp[0].Txid != twin.TxID().String() || sp[1].Txid != nid {
		t.Fatalf("spine %v", sp)
	}
}

// TestAdoptVoidsSuccessorWithNoRebuilder: with no Rebuild the successor
// is void, with a notice, never sent on a parent that will not be mined.
func TestAdoptVoidsSuccessorWithNoRebuilder(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	first, _, step, _ := adoptChain(ctx, t, d, e)
	sent := d.sent
	e.Net = &refusing{dev: d, refuse: map[string]bool{first.TxID().String(): true}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
	if err := e.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if en, _, _ := e.J.Get(step.TxID().String()); en.Status != state2.Void {
		t.Fatalf("step %+v, want void", en)
	}
	if d.sent != sent {
		t.Fatal("the dead step was broadcast")
	}
	found := false
	for _, n := range notes {
		found = found || (n.What == "void" && n.Txid == step.TxID().String())
	}
	if !found {
		t.Fatalf("notices %v", notes)
	}
}

// TestMinedBeforeHostsStillHosted: a token mined while its hosts were
// down is marked mined and still sent to them, once.
func TestMinedBeforeHostsStillHosted(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	ctree, first, origin := firstToken(ctx, t, e)
	e.Net = &hostsDown{dev: d}
	if err := e.SendToken(ctx, hall, origin, first, ctree); err == nil {
		t.Fatal("hosts down, and the send succeeded")
	}
	if n, err := e.Confirm(ctx); err != nil || n == 0 {
		t.Fatalf("confirm: %d %v", n, err)
	}
	r := &refusing{dev: d, refuse: map[string]bool{}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
	e.Net = r
	before := d.sent
	if err := e.Resend(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.subs[first.TxID().String()]; !ok || d.sent != before {
		t.Fatalf("subs %v, broadcasts %d: want hosts only", r.subs, d.sent-before)
	}
	en, _, _ := e.J.Get(first.TxID().String())
	if en.Status != state2.Mined || !en.Hosted || en.Height == 0 {
		t.Fatalf("%+v, want mined and hosted", en)
	}
	if len(e.J.Unsent()) != 0 {
		t.Fatal("still unsent")
	}
}

// spends reports tx spending an output of txid.
func spends(tx *transaction.Transaction, txid string) bool {
	for _, in := range tx.Inputs {
		if in.SourceTXID != nil && in.SourceTXID.String() == txid {
			return true
		}
	}
	return false
}

// releasing is a funder that takes fee inputs back.
type releasing struct {
	*coins
	back []string
}

func (r *releasing) ReleaseFee(_ context.Context, txid chainhash.Hash, vout uint32) error {
	r.back = append(r.back, fmt.Sprintf("%s:%d", txid, vout))
	return nil
}

// cascade is a chain whose first token's twin is mined: the first token,
// a step on it, and a root step on the step with the first token's
// anchor, all journaled and unsent. rebuild rebuilds any of them from its
// own record on whatever replaced its parents, and counts its calls.
type cascade struct {
	first, twin, step, rs *transaction.Transaction
	origin                [borgrec.OriginLen]byte
	calls                 map[string]int
	rebuild               Rebuilder
}

func newCascade(ctx context.Context, t *testing.T, d *dev, e *Engine) *cascade {
	t.Helper()
	root, dev1 := keys(t, 1), keys(t, 2)
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	c := &cascade{origin: borgrec.Outpoint(borgrec.Txid(ctree), 0), calls: map[string]int{}}
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Signers: Signers(perms, dev1.Pub()), Quorum: 1, Created: 1798761600, Origin: c.origin}.Org()
	apply(t, Lists{}, o, [4]borgrec.State{{}, {}, {}, {}})
	if c.first, err = e.First(ctx, root, ctree, 0, o); err != nil {
		t.Fatal(err)
	}
	n := NextStep(c.first, o, 1)
	var l Lists
	l.Put(borgrec.SetRoll, borgrec.Entry{Commitment: sha256.Sum256([]byte("g")), Qualifier: dev1.Pub()})
	apply(t, l, n, [4]borgrec.State{{}, {}, {}, {}})
	if c.step, err = e.Step(ctx, c.first, o, n, dev1); err != nil {
		t.Fatal(err)
	}
	r := NextRoot(c.step, n, borgrec.Txid(c.step), borgrec.ByRoot)
	if c.rs, err = e.RootStep(ctx, root, root, c.step, n, c.first, r); err != nil {
		t.Fatal(err)
	}
	if c.twin, err = transaction.NewTransactionFromHex(c.first.Hex()); err != nil {
		t.Fatal(err)
	}
	b := c.twin.Inputs[0].UnlockingScript.Bytes()
	c.twin.Inputs[0].UnlockingScript = script.NewFromBytes(append([]byte{0x4c}, b...))
	d.mineOne(c.twin)
	srcs := map[*transaction.Transaction][]*transaction.Transaction{c.first: {ctree}, c.step: {c.first}, c.rs: {c.step, c.first}}
	for _, x := range []*transaction.Transaction{c.first, c.step, c.rs} {
		if err := e.J.Add(state2.Entry{Kind: state2.KindToken, Hall: hall, Origin: originHex(c.origin), Seq: seqOf(state2.KindToken, x), Sources: hexes(srcs[x])}, x); err != nil {
			t.Fatal(err)
		}
	}
	// the parent of input i: what replaced it, else the journal's
	parentOf := func(old *transaction.Transaction, i int, parents map[chainhash.Hash]*transaction.Transaction) *transaction.Transaction {
		id := *old.Inputs[i].SourceTXID
		if p, ok := parents[id]; ok {
			return p
		}
		_, p, _ := e.J.Get(id.String())
		return p
	}
	c.rebuild = func(ctx context.Context, _ state2.Entry, old *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
		c.calls[old.TxID().String()]++
		ot, err := borgrec.ReadTokenScript(*old.Outputs[0].LockingScript)
		if err != nil {
			return nil, nil, err
		}
		p := parentOf(old, 0, parents)
		pt, err := borgrec.ReadTokenScript(*p.Outputs[0].LockingScript)
		if err != nil {
			return nil, nil, err
		}
		nr := *ot.Org
		nr.Prev = borgrec.Txid(p)
		if b, ok := parents[chainhash.Hash(nr.Base)]; ok {
			nr.Base = borgrec.Txid(b)
		} else if nr.Base == [32]byte(*old.Inputs[0].SourceTXID) {
			nr.Base = borgrec.Txid(p)
		}
		if nr.IsRoot() {
			a := parentOf(old, 1, parents)
			tx, err := e.RootStep(ctx, root, root, p, pt.Org, a, &nr)
			return tx, []*transaction.Transaction{p, a}, err
		}
		tx, err := e.Step(ctx, p, pt.Org, &nr, dev1)
		return tx, []*transaction.Transaction{p}, err
	}
	return c
}

func (c *cascade) refuseFirst(d *dev) *refusing {
	return &refusing{dev: d, refuse: map[string]bool{c.first.TxID().String(): true}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
}

// replacement is the live entry that replaced txid, or "".
func replacement(e *Engine, txid string) (state2.Entry, *transaction.Transaction) {
	for _, x := range e.J.List(func(x state2.Entry) bool { return x.Replaces == txid && x.Status != state2.Void }) {
		_, tx, _ := e.J.Get(x.Txid)
		return x, tx
	}
	return state2.Entry{}, nil
}

// TestRebuildRootStepOnBothParents: a root step spending a step and the
// first token's anchor, both replaced, is rebuilt once, on both new
// parents; the whole cascade is sent and passes the interpreter.
func TestRebuildRootStepOnBothParents(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	c := newCascade(ctx, t, d, e)
	e.Rebuild = c.rebuild
	e.Net = c.refuseFirst(d)
	if err := e.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	s2, stx := replacement(e, c.step.TxID().String())
	r2, rtx := replacement(e, c.rs.TxID().String())
	if stx == nil || rtx == nil {
		t.Fatal("not rebuilt")
	}
	if c.calls[c.rs.TxID().String()] != 1 || c.calls[c.step.TxID().String()] != 1 {
		t.Fatalf("rebuild calls %v, want one each", c.calls)
	}
	if *rtx.Inputs[0].SourceTXID != *stx.TxID() || *rtx.Inputs[1].SourceTXID != *c.twin.TxID() {
		t.Fatal("the root step is not on the new step and the twin's anchor")
	}
	if s2.Status != state2.Sent || r2.Status != state2.Sent {
		t.Fatalf("rebuilt %s %s, want sent", s2.Status, r2.Status)
	}
	for _, id := range []string{c.first.TxID().String(), c.step.TxID().String(), c.rs.TxID().String()} {
		if en, _, _ := e.J.Get(id); en.Status != state2.Void {
			t.Fatalf("%s %s, want void", id, en.Status)
		}
	}
	// the rebuilt transactions are valid on their new parents
	stx.Inputs[0].SourceTransaction = c.twin
	rtx.Inputs[0].SourceTransaction, rtx.Inputs[1].SourceTransaction = stx, c.twin
	if _, err := borgrec.CheckStepTx(c.twin, stx); err != nil {
		t.Fatalf("rebuilt step: %v", err)
	}
	if _, resume, err := borgrec.CheckRootTx(stx, c.twin, rtx); err != nil || resume {
		t.Fatalf("rebuilt root step: %v %v", resume, err)
	}
	sp := e.J.Spine(hall, originHex(c.origin))
	if len(sp) != 3 || sp[0].Txid != c.twin.TxID().String() || sp[1].Txid != s2.Txid || sp[2].Txid != r2.Txid {
		t.Fatalf("spine %v", sp)
	}
}

// TestCascadeResumesAfterCrash: each crash window converges on the next
// Resend or Confirm, rebuilding nothing twice.
func TestCascadeResumesAfterCrash(t *testing.T) {
	ctx := context.Background()
	twinEntry := func(c *cascade) state2.Entry {
		return state2.Entry{Kind: state2.KindToken, Hall: hall, Origin: originHex(c.origin), Seq: 0, Replaces: c.first.TxID().String(), Status: state2.Mined, Height: 1, Hosted: true}
	}
	for _, w := range []string{"twin journaled, original live", "original void, successors untouched", "step rebuilt, original step live", "the step's rebuild void since"} {
		t.Run(w, func(t *testing.T) {
			d := newDev()
			e := newEngine(t, d)
			c := newCascade(ctx, t, d, e)
			e.Rebuild = c.rebuild
			if err := e.J.Add(twinEntry(c), c.twin); err != nil {
				t.Fatal(err)
			}
			if w != "twin journaled, original live" {
				if err := e.J.MarkVoid(c.first.TxID().String(), "twin adopted", 0); err != nil {
					t.Fatal(err)
				}
			}
			var gone string
			if w == "step rebuilt, original step live" || w == "the step's rebuild void since" {
				stx, srcs, err := c.rebuild(ctx, state2.Entry{}, c.step, map[chainhash.Hash]*transaction.Transaction{*c.first.TxID(): c.twin})
				if err != nil {
					t.Fatal(err)
				}
				if err := e.J.Add(state2.Entry{Kind: state2.KindToken, Hall: hall, Origin: originHex(c.origin), Seq: 1, Sources: hexes(srcs), Replaces: c.step.TxID().String()}, stx); err != nil {
					t.Fatal(err)
				}
				if w == "the step's rebuild void since" {
					// the chain of replacements ends void: the step is dead,
					// and what spends it an orphan
					gone = stx.TxID().String()
					if err := e.J.MarkVoid(gone, "x", 0); err != nil {
						t.Fatal(err)
					}
					c.calls[c.step.TxID().String()] = 0
				}
			}
			if w == "original void, successors untouched" {
				// Resend finishes the cascade before it sends anything:
				// the step on the void original is never broadcast
				if err := e.Resend(ctx); err != nil {
					t.Fatalf("resend: %v", err)
				}
				if _, ok := d.trees[borgrec.Txid(c.step)]; ok {
					t.Fatal("the step on the replaced original was broadcast")
				}
				if c.calls[c.step.TxID().String()] != 1 {
					t.Fatalf("resend did not sweep: %v", c.calls)
				}
			}
			sent := d.sent
			if _, err := e.Confirm(ctx); err != nil {
				t.Fatalf("confirm: %v", err)
			}
			if d.sent != sent {
				t.Fatal("confirm broadcast during the sweep")
			}
			for _, id := range []string{c.first.TxID().String(), c.step.TxID().String(), c.rs.TxID().String()} {
				if en, _, _ := e.J.Get(id); en.Status != state2.Void {
					t.Fatalf("%s %s, want void", id, en.Status)
				}
			}
			if gone != "" {
				for _, id := range []string{c.step.TxID().String(), c.rs.TxID().String()} {
					if en, _, _ := e.J.Get(id); !en.Orphan {
						t.Fatalf("%s %+v, want an orphan", id, en)
					}
				}
				if len(c.calls) != 1 || c.calls[c.rs.TxID().String()] != 0 {
					t.Fatalf("rebuilt on a dead chain: %v", c.calls)
				}
				return
			}
			if c.calls[c.step.TxID().String()] != 1 || c.calls[c.rs.TxID().String()] != 1 {
				t.Fatalf("rebuild calls %v, want one each", c.calls)
			}
			_, stx := replacement(e, c.step.TxID().String())
			_, rtx := replacement(e, c.rs.TxID().String())
			if stx == nil || rtx == nil || stx.TxID().String() == gone || *rtx.Inputs[0].SourceTXID != *stx.TxID() {
				t.Fatal("not rebuilt on the live replacements")
			}
			if err := e.Resend(ctx); err != nil {
				t.Fatalf("resend: %v", err)
			}
			if c.calls[c.step.TxID().String()] != 1 || c.calls[c.rs.TxID().String()] != 1 {
				t.Fatalf("rebuilt again: %v", c.calls)
			}
		})
	}
}

// TestRebuildRefusedIfNotTheSameTransition: a rebuild with another
// record is refused, its fee given back, the successor and what spends it
// void, with notices.
func TestRebuildRefusedIfNotTheSameTransition(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	rel := &releasing{coins: &coins{k: key(0x50)}}
	e.Funder = rel
	var notes []Notice
	e.Notify = func(n Notice) { notes = append(notes, n) }
	c := newCascade(ctx, t, d, e)
	e.Rebuild = func(ctx context.Context, old state2.Entry, oldTx *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
		tx, srcs, err := c.rebuild(ctx, old, oldTx, parents)
		if err != nil {
			return nil, nil, err
		}
		// the same spend with the record's created time moved: not the
		// same transition
		ot, _ := borgrec.ReadTokenScript(*tx.Outputs[0].LockingScript)
		p := parents[*oldTx.Inputs[0].SourceTXID]
		pt, _ := borgrec.ReadTokenScript(*p.Outputs[0].LockingScript)
		nr := *ot.Org
		nr.Name = "Y"
		bad, berr := e.Step(ctx, p, pt.Org, &nr, keys(t, 2))
		if berr != nil {
			// a step may not rename: build with the lists changed instead
			nr = *ot.Org
			var l Lists
			l.Put(borgrec.SetRoll, borgrec.Entry{Commitment: sha256.Sum256([]byte("other")), Qualifier: keys(t, 2).Pub()})
			apply(t, l, &nr, [4]borgrec.State{{}, {}, {}, {}})
			if bad, berr = e.Step(ctx, p, pt.Org, &nr, keys(t, 2)); berr != nil {
				return nil, nil, berr
			}
		}
		_ = srcs
		return bad, []*transaction.Transaction{p}, nil
	}
	e.Net = c.refuseFirst(d)
	before := len(rel.back)
	_ = e.Resend(ctx)
	if en, _, _ := e.J.Get(c.step.TxID().String()); en.Status != state2.Void || !en.Orphan {
		t.Fatalf("step %+v, want void orphan", en)
	}
	if en, _, _ := e.J.Get(c.rs.TxID().String()); en.Status != state2.Void || !en.Orphan {
		t.Fatalf("root step %+v, want void orphan", en)
	}
	if _, tx := replacement(e, c.step.TxID().String()); tx != nil {
		t.Fatal("a refused rebuild was journaled")
	}
	if len(rel.back) != before+1 {
		t.Fatalf("fees given back %v", rel.back)
	}
	voids := 0
	for _, n := range notes {
		if n.What == "void" && errors.Is(n.Err, ErrRefused) {
			voids++
		}
	}
	if voids < 2 {
		t.Fatalf("notices %v", notes)
	}
}

// TestRebuildFeeBackWhenJournalFails: a rebuild the journal cannot take
// gives its fee input back.
func TestRebuildFeeBackWhenJournalFails(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	rel := &releasing{coins: &coins{k: key(0x50)}}
	e.Funder = rel
	c := newCascade(ctx, t, d, e)
	e.Rebuild = func(ctx context.Context, old state2.Entry, oldTx *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
		tx, srcs, err := c.rebuild(ctx, old, oldTx, parents)
		_ = e.J.Close()
		return tx, srcs, err
	}
	e.Net = c.refuseFirst(d)
	if err := e.Resend(ctx); !errors.Is(err, state2.ErrClosed) {
		t.Fatalf("resend: %v, want the journal's refusal", err)
	}
	if len(rel.back) != 1 {
		t.Fatalf("fees given back %v", rel.back)
	}
}

// TestSameTransition: a rebuild must spend the new parents, name them as
// prev and base, and keep the record.
func TestSameTransition(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	c := newCascade(ctx, t, d, e)
	parents := map[chainhash.Hash]*transaction.Transaction{*c.first.TxID(): c.twin}
	good, _, err := c.rebuild(ctx, state2.Entry{}, c.step, parents)
	if err != nil {
		t.Fatal(err)
	}
	if err := sameTransition(c.step, good, parents, fees); err != nil {
		t.Fatalf("good: %v", err)
	}
	if err := sameTransition(c.step, good, nil, fees); !errors.Is(err, ErrRebuild) {
		t.Fatalf("prev not mapped: %v", err)
	}
	moved, _ := transaction.NewTransactionFromHex(good.Hex())
	for i, in := range good.Inputs {
		moved.Inputs[i].SourceTransaction = in.SourceTransaction
	}
	moved.Inputs[0].SourceTXID = c.first.TxID()
	if err := sameTransition(c.step, moved, parents, fees); !errors.Is(err, ErrRebuild) {
		t.Fatalf("input on the old parent: %v", err)
	}
	// inputs mapped right, prev not: the old names the twin as prev, and
	// the map sends the twin elsewhere
	old2, _ := transaction.NewTransactionFromHex(good.Hex())
	old2.Inputs[0].SourceTXID = c.first.TxID()
	crossed := map[chainhash.Hash]*transaction.Transaction{*c.first.TxID(): c.twin, *c.twin.TxID(): c.first}
	if err := sameTransition(old2, good, crossed, fees); !errors.Is(err, ErrRebuild) {
		t.Fatalf("prev not the new parent: %v", err)
	}
}

// TestRebuildPassingErrorWaits: a Rebuild that fails for now (a locked
// wallet) leaves the entry as it is, unsent, for the next sweep; one that
// refuses for good (ErrRebuild) makes an orphan.
func TestRebuildPassingErrorWaits(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	c := newCascade(ctx, t, d, e)
	locked := true
	e.Rebuild = func(ctx context.Context, old state2.Entry, oldTx *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
		if locked {
			return nil, nil, errors.New("wallet locked")
		}
		return c.rebuild(ctx, old, oldTx, parents)
	}
	e.Net = c.refuseFirst(d)
	if err := e.Resend(ctx); !errors.Is(err, errPassing) {
		t.Fatalf("resend: %v, want the passing failure reported", err)
	}
	en, _, _ := e.J.Get(c.step.TxID().String())
	if en.Status != state2.Built || en.Orphan {
		t.Fatalf("step %+v, want left built", en)
	}
	if _, ok := d.trees[borgrec.Txid(c.step)]; ok {
		t.Fatal("the step was sent on its replaced parent")
	}
	locked = false
	if err := e.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if _, tx := replacement(e, c.step.TxID().String()); tx == nil {
		t.Fatal("not rebuilt once the wallet opened")
	}

	// for good: an orphan
	d2 := newDev()
	e2 := newEngine(t, d2)
	c2 := newCascade(ctx, t, d2, e2)
	e2.Rebuild = func(context.Context, state2.Entry, *transaction.Transaction, map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
		return nil, nil, fmt.Errorf("record gone: %w", ErrRebuild)
	}
	e2.Net = c2.refuseFirst(d2)
	_ = e2.Resend(ctx)
	if en, _, _ := e2.J.Get(c2.step.TxID().String()); !en.Orphan {
		t.Fatalf("step %+v, want an orphan", en)
	}
}

// TestConflictVoidedParentIsDead: a parent voided by a proven conflict,
// with no replacement, will never be mined: what spends it is an orphan.
func TestConflictVoidedParentIsDead(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	c := newCascade(ctx, t, d, e)
	e.Rebuild = c.rebuild
	if err := e.J.MarkVoid(c.first.TxID().String(), "spent by x", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	for _, id := range []string{c.step.TxID().String(), c.rs.TxID().String()} {
		if en, _, _ := e.J.Get(id); en.Status != state2.Void || !en.Orphan {
			t.Fatalf("%s %+v, want an orphan", id, en)
		}
	}
	if len(c.calls) != 0 {
		t.Fatalf("rebuilt on a dead parent: %v", c.calls)
	}
}

// TestReplacementChainFollowed: S replaced by S' (void since) replaced
// by S”: what spends S is rebuilt on S”.
func TestReplacementChainFollowed(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	c := newCascade(ctx, t, d, e)
	e.Rebuild = c.rebuild
	tok := func(x *transaction.Transaction, seq uint64, replaces string, srcs []*transaction.Transaction) {
		t.Helper()
		if err := e.J.Add(state2.Entry{Kind: state2.KindToken, Hall: hall, Origin: originHex(c.origin), Seq: seq, Sources: hexes(srcs), Replaces: replaces}, x); err != nil {
			t.Fatal(err)
		}
	}
	tok(c.twin, 0, c.first.TxID().String(), nil)
	on := map[chainhash.Hash]*transaction.Transaction{*c.first.TxID(): c.twin}
	s1, src1, err := c.rebuild(ctx, state2.Entry{}, c.step, on)
	if err != nil {
		t.Fatal(err)
	}
	s2, src2, err := c.rebuild(ctx, state2.Entry{}, c.step, on)
	if err != nil {
		t.Fatal(err)
	}
	if s1.TxID().IsEqual(s2.TxID()) {
		t.Fatal("two rebuilds, one txid")
	}
	tok(s1, 1, c.step.TxID().String(), src1)
	tok(s2, 1, s1.TxID().String(), src2)
	for _, id := range []string{c.first.TxID().String(), c.step.TxID().String(), s1.TxID().String()} {
		if err := e.J.MarkVoid(id, "replaced", 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	_, rtx := replacement(e, c.rs.TxID().String())
	if rtx == nil || *rtx.Inputs[0].SourceTXID != *s2.TxID() {
		t.Fatal("the root step is not rebuilt on the end of the chain")
	}
}

// TestCarrierOnReplacedTreeOrphaned: a carrier on a tree whose twin was
// adopted is an orphan: never rebuilt, its funding input never released.
func TestCarrierOnReplacedTreeOrphaned(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	rel := &releasing{coins: &coins{k: key(0x50)}}
	e.Funder = rel
	calls := 0
	e.Rebuild = func(context.Context, state2.Entry, *transaction.Transaction, map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
		calls++
		return nil, nil, errors.New("never")
	}
	iss := keys(t, 7)
	tree, err := e.FundingTree(ctx, iss, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.J.Add(state2.Entry{Kind: state2.KindTree, Issuer: hex.EncodeToString(iss.Pub())}, tree); err != nil {
		t.Fatal(err)
	}
	tr, v, err := e.NextOutput(ctx, iss)
	if err != nil {
		t.Fatal(err)
	}
	cr, err := e.PublishOn(ctx, hall, [borgrec.OriginLen]byte{}, iss, policy(t, iss, 1), tr, v)
	if !errors.Is(err, ErrPending) {
		t.Fatalf("carrier: %v", err)
	}
	twin, _ := transaction.NewTransactionFromHex(tree.Hex())
	b := twin.Inputs[0].UnlockingScript.Bytes()
	twin.Inputs[0].UnlockingScript = script.NewFromBytes(append([]byte{0x4c}, b...))
	if err := e.J.Add(state2.Entry{Kind: state2.KindTree, Issuer: hex.EncodeToString(iss.Pub()), Replaces: tree.TxID().String()}, twin); err != nil {
		t.Fatal(err)
	}
	if err := e.J.MarkVoid(tree.TxID().String(), "twin adopted", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if en, _, _ := e.J.Get(cr.TxID().String()); en.Status != state2.Void || !en.Orphan {
		t.Fatalf("carrier %+v, want an orphan", en)
	}
	if calls != 0 || len(rel.back) != 0 {
		t.Fatalf("rebuild calls %d, fees back %v", calls, rel.back)
	}
}

// TestSameTransitionChange: the change may be there or not, but the fee
// is capped: the change cannot become fee.
func TestSameTransitionChange(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	c := newCascade(ctx, t, d, e)
	parents := map[chainhash.Hash]*transaction.Transaction{*c.first.TxID(): c.twin}
	good, _, err := c.rebuild(ctx, state2.Entry{}, c.step, parents)
	if err != nil {
		t.Fatal(err)
	}
	// the same spend without change, its fee coin just enough
	noChange := func(extra uint64) *transaction.Transaction {
		x, _ := transaction.NewTransactionFromHex(good.Hex())
		for i, in := range good.Inputs {
			x.Inputs[i].SourceTransaction = in.SourceTransaction
		}
		x.Outputs = x.Outputs[:1]
		want, err := fees.For(x.Size())
		if err != nil {
			t.Fatal(err)
		}
		fin := x.Inputs[len(x.Inputs)-1]
		coin := transaction.NewTransaction()
		for i := uint32(0); i <= fin.SourceTxOutIndex; i++ {
			coin.AddOutput(&transaction.TransactionOutput{Satoshis: 0, LockingScript: &script.Script{0x51}})
		}
		var others uint64
		for _, in := range x.Inputs[:len(x.Inputs)-1] {
			others += in.SourceTxOutput().Satoshis
		}
		coin.Outputs[fin.SourceTxOutIndex].Satoshis = x.Outputs[0].Satoshis + want + extra - others
		fin.SourceTransaction = coin
		return x
	}
	if err := sameTransition(c.step, noChange(0), parents, fees); err != nil {
		t.Fatalf("no change: %v", err)
	}
	if err := sameTransition(c.step, noChange(100000), parents, fees); !errors.Is(err, ErrRebuild) {
		t.Fatalf("change turned to fee: %v", err)
	}
	if err := sameTransition(c.step, good, parents, fees); err != nil {
		t.Fatalf("with change: %v", err)
	}
}

// TestRebuildFeeKeptAfterFsyncError: after an fsync error the line may be
// on disk, so the fee input is not given back.
func TestRebuildFeeKeptAfterFsyncError(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	rel := &releasing{coins: &coins{k: key(0x50)}}
	e.Funder = rel
	c := newCascade(ctx, t, d, e)
	e.Rebuild = c.rebuild
	defer func(f func(*state2.Journal, state2.Entry, *transaction.Transaction) error) { journalAdd = f }(journalAdd)
	journalAdd = func(*state2.Journal, state2.Entry, *transaction.Transaction) error {
		return errors.New("state2: fsync failed: sync: input/output error")
	}
	e.Net = c.refuseFirst(d)
	if err := e.Resend(ctx); err == nil {
		t.Fatal("resend hid the journal failure")
	}
	if len(rel.back) != 0 {
		t.Fatalf("fee given back after an fsync error: %v", rel.back)
	}
}

var errMissing = errors.New("rpc error -25: TX rejected: Missing inputs")

// TestUnsentDoubleSpent: a tree the node answers "missing inputs" for is
// kept while its fee coin is unspent, and made void once another
// transaction spends that coin: never kept as unsent forever.
func TestUnsentDoubleSpent(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	d.fail = errMissing
	tx, err := e.ChainTree(ctx, keys(t, 1), 1)
	if !errors.Is(err, ErrUnsent) || tx == nil {
		t.Fatalf("first send: %v", err)
	}
	id := tx.TxID().String()
	if ent, _, _ := e.J.Get(id); ent.Status == state2.Void {
		t.Fatal("void with its coin unspent")
	}
	in := tx.Inputs[0]
	d.spentBy[fmt.Sprintf("%s:%d", in.SourceTXID, in.SourceTxOutIndex)] = [32]byte{7}
	_ = e.Resend(ctx)
	if ent, _, _ := e.J.Get(id); ent.Status != state2.Void {
		t.Fatalf("status %q after its coin was spent elsewhere, want void", ent.Status)
	}
}

// TestResendPastUnsent: an entry the network does not take holds back
// only its own descendants; an independent chain behind it is sent.
func TestResendPastUnsent(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	d.fail = errMissing
	a, _ := e.ChainTree(ctx, keys(t, 1), 1)
	b, _ := e.ChainTree(ctx, keys(t, 2), 1)
	d.fail = nil
	d.failOnly = map[[32]byte]error{borgrec.Txid(a): errMissing}
	if err := e.Resend(ctx); !errors.Is(err, ErrUnsent) {
		t.Fatalf("resend: %v", err)
	}
	if ent, _, _ := e.J.Get(b.TxID().String()); ent.Status == state2.Built {
		t.Fatal("the independent tree stayed unsent behind the stuck one")
	}
	if ent, _, _ := e.J.Get(a.TxID().String()); ent.Status != state2.Built {
		t.Fatalf("stuck tree is %q", ent.Status)
	}
}

// TestResendPastVoided: an entry the spend view proves dead is voided and
// Resend alone goes on to an independent entry behind it.
func TestResendPastVoided(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	d.fail = errMissing
	a, _ := e.ChainTree(ctx, keys(t, 1), 1)
	b, _ := e.ChainTree(ctx, keys(t, 2), 1)
	d.fail = nil
	d.failOnly = map[[32]byte]error{borgrec.Txid(a): errMissing}
	in := a.Inputs[0]
	d.spentBy[fmt.Sprintf("%s:%d", in.SourceTXID, in.SourceTxOutIndex)] = [32]byte{7}
	_ = e.Resend(ctx)
	if ent, _, _ := e.J.Get(a.TxID().String()); ent.Status != state2.Void {
		t.Fatalf("dead tree is %q", ent.Status)
	}
	if ent, _, _ := e.J.Get(b.TxID().String()); ent.Status == state2.Built {
		t.Fatal("the independent tree stayed unsent behind the voided one")
	}
}

// TestHalt: a signer of a quorum-1 chain spends the token output to no
// token; the unlock passes the interpreter. A stranger, too few or too
// many keys, and keys out of signer order are refused before signing.
func TestHalt(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDev())
	root, dev1, dev2, other := keys(t, 1), keys(t, 2), keys(t, 3), keys(t, 9)
	ctree, err := e.ChainTree(ctx, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	o := FirstRecord{Hall: hall, Name: "X", Root: root.Pub(), Signers: Signers(perms, dev1.Pub(), dev2.Pub()), Quorum: 1, Created: 1798761600, Origin: origin}.Org()
	apply(t, Lists{}, o, [4]borgrec.State{{}, {}, {}, {}})
	first, err := e.First(ctx, root, ctree, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Builder.Halt(ctx, first, o, other); err == nil {
		t.Fatal("a stranger halted the chain")
	}
	if _, err := e.Builder.Halt(ctx, first, o, dev1, dev2); err == nil {
		t.Fatal("two keys on a quorum of 1")
	}
	h, err := e.Halt(ctx, first, o, dev2)
	if err != nil {
		t.Fatal(err)
	}
	run(t, "halt", h)
	if *h.Inputs[0].SourceTXID != *first.TxID() || h.Inputs[0].SourceTxOutIndex != borgrec.VoutToken {
		t.Fatal("the halt does not spend the token output")
	}
	if _, err := borgrec.ReadTokenScript(*h.Outputs[0].LockingScript); err == nil {
		t.Fatal("a halt's output reads as a token")
	}
	q2 := *o
	q2.Quorum = 2
	lo, hi := dev1, dev2
	if Position(o.Signers, lo.Pub()) > Position(o.Signers, hi.Pub()) {
		lo, hi = hi, lo
	}
	if _, err := e.Builder.Halt(ctx, first, &q2, hi, lo); err == nil {
		t.Fatal("keys out of signer order")
	}
	if _, err := e.Builder.Halt(ctx, first, &q2, dev1); err == nil {
		t.Fatal("one key on a quorum of 2")
	}
}

// TestCarrierWaitsForMinedTree: a carrier on a funding tree broadcast but
// not yet mined is pending, not sent (the hosts refuse it without the
// tree's proof: the lab's group create); once the tree mines, Resend sends
// it.
func TestCarrierWaitsForMinedTree(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	d.hold = true
	e := newEngine(t, d)
	iss := keys(t, 7)
	var origin [borgrec.OriginLen]byte
	c, _, err := e.Publish(ctx, hall, origin, iss, policy(t, iss, 0))
	if !errors.Is(err, ErrPending) {
		t.Fatalf("publish on an unmined tree: %v", err)
	}
	if ent, _, _ := e.J.Get(c.TxID().String()); ent.Status == state2.Sent {
		t.Fatal("carrier sent before its tree mined")
	}
	d.mine()
	if err := e.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if ent, _, _ := e.J.Get(c.TxID().String()); ent.Status != state2.Sent {
		t.Fatalf("carrier is %q after its tree mined", ent.Status)
	}
}

// TestCarrierOnUnsentTree: a new funding tree the node does not take yet
// (its fee coin not seen) still carries the carrier: the carrier is
// pending, not an error, so the command goes on to its token.
func TestCarrierOnUnsentTree(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	iss := keys(t, 7)
	var origin [borgrec.OriginLen]byte
	d.fail = errMissing
	c, _, err := e.Publish(ctx, hall, origin, iss, policy(t, iss, 0))
	if !errors.Is(err, ErrPending) || c == nil {
		t.Fatalf("publish on an unsent tree: %v", err)
	}
	d.fail = nil
	_ = e.Resend(ctx)
	_, _ = e.Confirm(ctx)
	if err := e.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if ent, _, _ := e.J.Get(c.TxID().String()); ent.Status != state2.Sent {
		t.Fatalf("carrier is %q", ent.Status)
	}
}

// TestUnsentVoidedAfterBlocks: an entry no node takes ("missing inputs":
// an input that never arrives) and whose inputs no spend view names
// another spender of starts a clock at the tip on its first refusal. Once
// RebroadcastAfter blocks pass with no node taking it, it is void with a
// notice, and so is what spends it; before then it stays built.
func TestUnsentVoidedAfterBlocks(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	d.height = 100
	e := newEngine(t, d)
	e.Tip, e.RebroadcastAfter = d.tip, 3
	var voided []string
	e.Notify = func(n Notice) {
		if n.What == "void" {
			voided = append(voided, n.Txid)
		}
	}
	d.fail = errMissing
	tx, err := e.ChainTree(ctx, keys(t, 1), 1)
	if !errors.Is(err, ErrUnsent) || tx == nil {
		t.Fatalf("first send: %v", err)
	}
	id := tx.TxID().String()
	if ent, _, _ := e.J.Get(id); ent.Status != state2.Built || ent.At != 100 {
		t.Fatalf("after the first refusal: %+v, want built at 100", ent)
	}
	d.height = 102
	_ = e.Resend(ctx)
	if ent, _, _ := e.J.Get(id); ent.Status != state2.Built {
		t.Fatalf("void after 2 blocks: %q", ent.Status)
	}
	d.height = 103
	if err := e.Resend(ctx); !errors.Is(err, ErrRefused) {
		t.Fatalf("resend after 3 blocks: %v, want ErrRefused", err)
	}
	if ent, _, _ := e.J.Get(id); ent.Status != state2.Void {
		t.Fatalf("status %q after 3 blocks with no node taking it, want void", ent.Status)
	}
	if len(voided) != 1 || voided[0] != id {
		t.Fatalf("void notices %v", voided)
	}
	if len(e.J.Unsent()) != 0 {
		t.Fatalf("still unsent: %+v", e.J.Unsent())
	}
}

// downNet is a chain view that does not answer spends or statuses.
type downNet struct{ *dev }

func (n downNet) SpentBy(context.Context, chainhash.Hash, uint32) (chainhash.Hash, bool, error) {
	return chainhash.Hash{}, false, errors.New("down")
}

func (n downNet) Status(context.Context, chainhash.Hash) (TxStatus, error) {
	return TxStatus{}, errors.New("down")
}

// noSpends is a chain view whose spend source alone does not answer.
type noSpends struct{ *dev }

func (n noSpends) SpentBy(context.Context, chainhash.Hash, uint32) (chainhash.Hash, bool, error) {
	return chainhash.Hash{}, false, errors.New("down")
}

// TestVoidFinalOnMinedSpender (R20, the race loser): a token voided
// because another transaction spends its input is final once that
// spender is FinalDepth blocks deep, and so is every orphan that rode it;
// nothing is outstanding after. Shallower, the void is not final and is
// still outstanding; so is a void whose spender is not mined, or whose
// chain view does not answer.
func TestVoidFinalOnMinedSpender(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	e.Tip = d.tip
	c := newCascade(ctx, t, d, e) // c.twin, mined, spends c.first's inputs
	first := c.first.TxID().String()
	if err := e.J.MarkVoid(first, "spent by the winner", d.height); err != nil {
		t.Fatal(err)
	}
	// the chain view down: no proof, no error, not final
	e.Net = downNet{d}
	d.height += FinalDepth
	_, _ = e.Confirm(ctx) // the other entries' statuses fail too
	if en, _, _ := e.J.Get(first); en.Final {
		t.Fatalf("%+v: final with the chain view down", en)
	}
	e.Net = d
	d.height -= FinalDepth
	// the spender mined at d.height-1 is one block deep: not yet
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if en, _, _ := e.J.Get(first); en.Final || e.Outstanding(ctx) == 0 {
		t.Fatalf("%+v: final one block deep", en)
	}
	if n := e.Shallow(); n != 1 {
		t.Fatalf("shallow %d, want the one void waiting for depth", n)
	}
	d.height += FinalDepth
	if _, err := e.Confirm(ctx); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	for _, id := range []string{first, c.step.TxID().String(), c.rs.TxID().String()} {
		if en, _, _ := e.J.Get(id); en.Status != state2.Void || !en.Final {
			t.Fatalf("%s %+v, want a final void", id, en)
		}
	}
	if n := e.Outstanding(ctx); n != 0 {
		t.Fatalf("outstanding %d after the voids are final", n)
	}

	d2 := newDev()
	d2.hold = true
	e2 := newEngine(t, d2)
	e2.Tip = d2.tip
	tree, err := e2.ChainTree(ctx, keys(t, 1), 1)
	if err != nil {
		t.Fatal(err)
	}
	delete(d2.pool, borgrec.Txid(tree))
	id := tree.TxID().String()
	if err := e2.J.MarkVoid(id, "no node took it", d2.height); err != nil {
		t.Fatal(err)
	}
	in := tree.Inputs[0]
	d2.spentBy[fmt.Sprintf("%s:%d", in.SourceTXID, in.SourceTxOutIndex)] = [32]byte{9} // not mined
	d2.height += FinalDepth
	if _, err := e2.Confirm(ctx); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if en, _, _ := e2.J.Get(id); en.Final {
		t.Fatalf("%+v: final with no mined spender", en)
	}
	if n := e2.Outstanding(ctx); n != 1 {
		t.Fatalf("outstanding %d, want the void not yet final", n)
	}
}

// TestVoidFinalOnMinedReplacement: a token voided for a twin adopted in
// its place is final once the twin is FinalDepth blocks deep.
func TestVoidFinalOnMinedReplacement(t *testing.T) {
	ctx := context.Background()
	d := newDev()
	e := newEngine(t, d)
	e.Tip = d.tip
	ctree, first, origin := firstToken(ctx, t, e)
	twin, err := transaction.NewTransactionFromHex(first.Hex())
	if err != nil {
		t.Fatal(err)
	}
	b := twin.Inputs[0].UnlockingScript.Bytes()
	twin.Inputs[0].UnlockingScript = script.NewFromBytes(append([]byte{0x4c}, b...))
	d.mineOne(twin)
	e.Net = &refusing{dev: d, refuse: map[string]bool{first.TxID().String(): true}, hostRefuse: map[string]bool{}, subs: map[string]int{}}
	_ = e.SendToken(ctx, hall, origin, first, ctree)
	id := first.TxID().String()
	if en, _, _ := e.J.Get(id); en.Status != state2.Void || en.Final {
		t.Fatalf("ours %+v, want void, not final", en)
	}
	// the spend source down: only the replacement can prove it
	e.Net = noSpends{d}
	_, _ = e.Confirm(ctx)
	if en, _, _ := e.J.Get(id); en.Final {
		t.Fatalf("ours %+v: final before the twin is deep", en)
	}
	d.height += FinalDepth
	_, _ = e.Confirm(ctx) // the other entries' statuses fail too
	if en, _, _ := e.J.Get(id); !en.Final {
		t.Fatalf("ours %+v, want final once the twin is deep", en)
	}
}
