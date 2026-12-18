package reader_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/readertest"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
	"github.com/lightwebinc/borg/reader"
)

var (
	ctx  = context.Background()
	now  = time.Unix(v2.Created, 0).UTC()
	dev  = readertest.Dev
	dave = readertest.Dave
	team = readertest.Team
)

type fixture struct{ *readertest.Fixture }

func newFixture(t *testing.T) fixture {
	t.Helper()
	return fixture{readertest.NewFixture()}
}

func (f fixture) reader() *reader.Reader {
	r := f.W.Reader()
	r.Now = func() time.Time { return now }
	return r
}

func (f fixture) read(t *testing.T, r *reader.Reader) *reader.Org {
	t.Helper()
	o, err := r.Read(ctx, f.A.Hall, f.A.Origin)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return o
}

func effective(t *testing.T, o *reader.Org, p v2.Party) string {
	t.Helper()
	got, err := o.Effective(ctx, p.Pub())
	if err != nil {
		t.Fatalf("effective: %v", err)
	}
	return fmt.Sprint(got)
}

func TestReadLive(t *testing.T) {
	f := newFixture(t)
	o := f.read(t, f.reader())
	if o.Status != borgrec.StatusLive || o.Walk.Tip != f.A.Tip() || len(o.Walk.Steps) != 1 || o.Pending {
		t.Fatalf("status %s tip %x steps %d", o.Status, o.Walk.Tip, len(o.Walk.Steps))
	}
	root, h := o.Root()
	if root != borgrec.Txid(f.A.Tx[0]) || h != 101 {
		t.Fatalf("root %x at %d", root, h)
	}
}

func TestMembers(t *testing.T) {
	f := newFixture(t)
	o := f.read(t, f.reader())
	for _, c := range []struct {
		p    v2.Party
		want bool
	}{{v2.Alice, true}, {v2.Bob, true}, {v2.Carol, false}, {dave, false}, {v2.Thief, false}, {readertest.Eve, true}, {v2.Root, false}} {
		got, err := o.Member(ctx, c.p.Pub())
		if err != nil || got != c.want {
			t.Errorf("%s: member %v %v, want %v", c.p.Name, got, err, c.want)
		}
	}
}

func TestEffective(t *testing.T) {
	f := newFixture(t)
	o := f.read(t, f.reader())
	for _, c := range []struct {
		p    v2.Party
		want string
	}{
		{v2.Alice, "[bweb/page/write bweb/site/*]"},
		{v2.Bob, "[bweb/page/write]"},         // through the group, attenuated
		{v2.Thief, "[]"},                      // in the group, but his grant has no reveal in a transparent org
		{readertest.Eve, "[bweb/page/write]"}, // added to the group by a signer
		{v2.Carol, "[bweb/page/read]"},        // kind 2: a member of B's group, not of A
		{dave, "[]"},                          // a member of B, not of its group; not a member of A
		{v2.Root, "[]"},
	} {
		if got := effective(t, o, c.p); got != c.want {
			t.Errorf("%s: %s, want %s", c.p.Name, got, c.want)
		}
	}
}

// A host that withholds a definition, a binding or a group record can
// only narrow: the role carries nothing, the binding gives nothing, the
// group fails closed.
func TestWithheldCarriersNarrow(t *testing.T) {
	for _, c := range []struct {
		hide string
		who  v2.Party
		want string
	}{
		{"def/moderator", v2.Alice, "[]"},
		{"bind/alice", v2.Alice, "[]"},
		{"bind/team", v2.Bob, "[]"},
		{"group/0", v2.Bob, "[]"},
		{"group/1", readertest.Eve, "[]"},
		{"grant/alice", v2.Alice, "[]"},
		{"bind/partners", v2.Carol, "[]"},
		{"b/group/0", v2.Carol, "[]"},
		{"b/grant/carol", v2.Carol, "[]"},
	} {
		t.Run(c.hide, func(t *testing.T) {
			f := newFixture(t)
			f.W.HideCarrier(f.E[c.hide].Commitment)
			o := f.read(t, f.reader())
			if got := effective(t, o, c.who); got != c.want {
				t.Fatalf("%s with %s withheld: %s, want %s", c.who.Name, c.hide, got, c.want)
			}
		})
	}
}

// A host that answers an old tip: the step after it is withheld from
// every host, and the spend source names it. The reader cannot judge it,
// so it is unverified, never the older state.
func TestHostAnswersOldTip(t *testing.T) {
	f := newFixture(t)
	f.W.Withhold(f.A.Tip())
	o, err := f.reader().Read(ctx, f.A.Hall, f.A.Origin)
	if !errors.Is(err, reader.ErrUnverified) || !errors.Is(err, reader.ErrNotYet) || o.Status != borgrec.StatusUnverified {
		t.Fatalf("got %s %v", o.Status, err)
	}
	f.W.SendTx = true // the spend source gives the bytes: live again
	if o, err := f.reader().Read(ctx, f.A.Hall, f.A.Origin); err != nil || o.Walk.Tip != f.A.Tip() {
		t.Fatalf("with the source's bytes: %v", err)
	}
}

// A spend source behind the reader's tip: 3 blocks is fresh, 4 is not.
// Its blocks must be the reader's own. A source a few blocks behind
// catches up (not yet); one more than NotYetBlocks behind is a source that
// does not answer, so a stale source cannot keep a reader waiting; one on
// another chain fails a check.
func TestSpendSourceFreshness(t *testing.T) {
	const ok, notYet, noAnswer, evidence = "ok", "not yet", "no answer", "evidence"
	for _, c := range []struct {
		lag  uint32
		fork bool
		want string
	}{
		{0, false, ok}, {3, false, ok}, {4, false, notYet}, {reader.NotYetBlocks, false, notYet},
		{reader.NotYetBlocks + 1, false, noAnswer}, {0, true, evidence},
	} {
		t.Run(fmt.Sprintf("lag-%d-fork-%v", c.lag, c.fork), func(t *testing.T) {
			f := newFixture(t)
			f.W.Lag, f.W.Fork = c.lag, c.fork
			o, err := f.reader().Read(ctx, f.A.Hall, f.A.Origin)
			if (c.want == ok) != (err == nil) || (c.want == ok && o.Status != borgrec.StatusLive) {
				t.Fatalf("got %s %v", o.Status, err)
			}
			if c.want == ok {
				return
			}
			got := evidence
			switch {
			case !errors.Is(err, reader.ErrUnverified):
				t.Fatalf("got %v", err)
			case errors.Is(err, reader.ErrNotYet):
				got = notYet
			case errors.Is(err, reader.ErrNoAnswer):
				got = noAnswer
			}
			if got != c.want {
				t.Fatalf("%s, want %s: %v", got, c.want, err)
			}
		})
	}
	f := newFixture(t)
	f.W.SpendErr = errors.New("down")
	if _, err := f.reader().Read(ctx, f.A.Hall, f.A.Origin); !errors.Is(err, reader.ErrUnverified) ||
		!errors.Is(err, reader.ErrNoAnswer) || errors.Is(err, reader.ErrNotYet) {
		t.Fatalf("no spend source: %v", err)
	}
}

func TestHalted(t *testing.T) {
	f := newFixture(t)
	f.A.Halt(dev)
	o := f.read(t, f.reader())
	if o.Status != borgrec.StatusHalted || o.Walk.Tip != f.A.Tip() {
		t.Fatalf("got %s", o.Status)
	}
	if got := effective(t, o, v2.Alice); got != "[bweb/page/write bweb/site/*]" {
		t.Fatalf("halted state: %s", got)
	}
}

func TestPendingSpend(t *testing.T) {
	f := newFixture(t)
	f.W.Unmined(borgrec.Outpoint(f.A.Tip(), borgrec.VoutToken))
	o := f.read(t, f.reader())
	if o.Status != borgrec.StatusLive || !o.Pending {
		t.Fatalf("got %s pending %v", o.Status, o.Pending)
	}
}

// Descent: a reader that held a tip refuses a later answer under the same
// root token that ends before it, and keeps what it held.
func TestRollbackRefused(t *testing.T) {
	f := newFixture(t)
	r := f.reader()
	f.read(t, r)
	// The same reader now sees a world one block shorter: the step is not
	// mined there, as a lying spend source and host would answer.
	g := newFixture(t)
	g.W.Tip = g.W.Height(g.A.Tip()) - 1
	r2 := g.reader()
	r2.Memory = r.Memory
	if _, err := r2.Read(ctx, g.A.Hall, g.A.Origin); !errors.Is(err, reader.ErrRollback) || errors.Is(err, reader.ErrNotYet) {
		t.Fatalf("got %v", err)
	}
	if h, _ := r.Memory.Held(f.A.Hall, f.A.Origin); h.Tip != f.A.Tip() {
		t.Fatal("the held tip moved")
	}
}

// A step forward and a resume are accepted by a reader that held the tip.
func TestDescentForwardAndResume(t *testing.T) {
	f := newFixture(t)
	r := f.reader()
	f.read(t, r)
	f.A.Step(dev, nil, []borgrec.Entry{f.E["bind/alice"]})
	o := f.read(t, r)
	if got := effective(t, o, v2.Alice); got != "[]" {
		t.Fatalf("after unbinding: %s", got)
	}
	f.A.RootStep([]borgrec.Entry{f.E["bind/alice"]}, nil)
	o = f.read(t, r)
	if o.Walk.Tip != f.A.Tip() || len(o.Walk.Spine) != 2 || effective(t, o, v2.Alice) != "[bweb/page/write bweb/site/*]" {
		t.Fatalf("after the root step: %d %x", len(o.Walk.Spine), o.Walk.Tip)
	}
}

// A spend source that names another chain's token as the origin's spender
// is not believed.
func TestOriginSpenderOfAnotherOrg(t *testing.T) {
	f := newFixture(t)
	r := f.reader()
	if _, err := r.Read(ctx, f.A.Hall, f.B.Origin); !errors.Is(err, reader.ErrUnverified) || errors.Is(err, reader.ErrNotYet) {
		t.Fatalf("got %v", err)
	}
	if _, err := r.Read(ctx, f.A.Hall, borgrec.Outpoint(v2.Label("nothing"), 0)); !errors.Is(err, reader.ErrNoOrg) {
		t.Fatalf("got %v", err)
	}
}

// No going back: a group read below what the reader has seen keys nothing.
func TestGroupBehind(t *testing.T) {
	f := newFixture(t)
	r := f.reader()
	o := f.read(t, r)
	st, err := o.Group(ctx, team)
	if err != nil || st.Tip.Seq != 1 {
		t.Fatalf("group: %v", err)
	}
	if err := r.Memory.See(f.A.Hall, f.A.Origin, team, 2, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Group(ctx, team); !errors.Is(err, reader.ErrBehind) {
		t.Fatalf("got %v", err)
	}
	if got := effective(t, o, v2.Bob); got != "[]" {
		t.Fatalf("a group behind gives nothing: %s", got)
	}
}

func TestUnresolvedSet(t *testing.T) {
	f := newFixture(t)
	o := f.read(t, f.reader())
	o.Sets.Resolved[borgrec.SetPolicy] = false
	if _, err := o.Effective(ctx, v2.Alice.Pub()); !errors.Is(err, reader.ErrUnresolved) {
		t.Fatalf("got %v", err)
	}
	o.Sets.Resolved[borgrec.SetPolicy] = true
	o.Sets.Resolved[borgrec.SetRoll] = false
	if got := effective(t, o, v2.Alice); got != "[]" {
		t.Fatalf("unresolved roll: %s", got)
	}
}

func TestNoReader(t *testing.T) {
	if _, err := (&reader.Reader{}).Read(ctx, v2.Hall, [borgrec.OriginLen]byte{}); !errors.Is(err, reader.ErrNoReader) {
		t.Fatalf("got %v", err)
	}
}

// A recovery anchor's "unspent" is final only as of a block 1,008 above
// its root token's successor; until then it is asked again at every read.
func TestRecoveryAnswerFinal(t *testing.T) {
	f := newFixture(t)
	f.A.Height = 2000
	f.A.RootStep(nil, nil)
	r := f.reader()
	ask := func() int {
		before := f.W.Asked
		f.read(t, r)
		return f.W.Asked - before
	}
	f.W.Tip = 2000 + 1007
	young := ask()
	if again := ask(); again != young {
		t.Fatalf("an answer under 1,008 blocks was kept: %d then %d", young, again)
	}
	f.W.Tip = 2000 + 1008
	old := ask()
	if again := ask(); again != old-1 {
		t.Fatalf("a final answer was asked again: %d then %d", old, again)
	}
}

// lyingHost answers, for one commitment, another carrier that verifies.
type lyingHost struct {
	reader.Host
	target, with [32]byte
}

func (h lyingHost) Carrier(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, c [32]byte) (*transaction.Transaction, error) {
	if c == h.target {
		c = h.with
	}
	return h.Host.Carrier(ctx, hall, origin, c)
}

// A host that answers another carrier for a commitment is passed over,
// and the next host's answer is taken.
func TestLyingHostCarrier(t *testing.T) {
	f := newFixture(t)
	r := f.reader()
	honest := r.Hosts[0]
	r.Hosts = []reader.Host{lyingHost{Host: honest, target: f.E["def/moderator"].Commitment, with: f.E["def/partner"].Commitment}, honest}
	o := f.read(t, r)
	if got := effective(t, o, v2.Alice); got != "[bweb/page/write bweb/site/*]" {
		t.Fatalf("got %s", got)
	}
	if len(o.Faults) == 0 {
		t.Fatal("the lying host is not named")
	}
}

// swapSpends answers the tip's token output with the right txid and the
// bytes of another mined transaction.
type swapSpends struct {
	reader.Spends
	at [borgrec.OriginLen]byte
	tx *transaction.Transaction
}

func (s swapSpends) Spend(ctx context.Context, o [borgrec.OriginLen]byte) (reader.Spend, error) {
	sp, err := s.Spends.Spend(ctx, o)
	if o == s.at && sp.Spent {
		sp.By = s.tx
	}
	return sp, err
}

func TestSpendBytesOfAnotherTx(t *testing.T) {
	f := newFixture(t)
	parent := f.A.Tx[0]
	f.A.Step(dev, nil, nil)
	r := f.reader()
	r.Spends = swapSpends{Spends: r.Spends, at: borgrec.Outpoint(borgrec.Txid(f.A.Tx[1]), borgrec.VoutToken), tx: parent}
	f.W.Withhold(f.A.Tip())
	if _, err := r.Read(ctx, f.A.Hall, f.A.Origin); !errors.Is(err, reader.ErrUnverified) || errors.Is(err, reader.ErrNotYet) {
		t.Fatalf("got %v", err)
	}
}

// withProof is tx with a Merkle path to a block at height that holds it
// alone: the world's own form of proof, at a height of the caller's.
func withProof(t *testing.T, tx *transaction.Transaction, height uint32) *transaction.Transaction {
	t.Helper()
	c, err := transaction.NewTransactionFromBytes(tx.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	h, yes := chainhash.Hash(borgrec.Txid(c)), true
	c.MerklePath = transaction.NewMerklePath(height, [][]*transaction.PathElement{{{Offset: 0, Hash: &h, Txid: &yes}}})
	return c
}

// A proof that does not verify against the reader's headers fails a check
// and is no wait; a proof above the reader's header tip is: its headers
// catch up.
func TestBadProofIsNotAWait(t *testing.T) {
	for _, c := range []struct {
		name   string
		height func(f fixture) uint32
		notYet bool
	}{
		{"below-the-tip", func(f fixture) uint32 { return f.W.Height(f.A.Tip()) - 1 }, false},
		{"above-the-tip", func(f fixture) uint32 { return f.W.Tip + 1 }, true},
		{"at-the-bound", func(f fixture) uint32 { return f.W.Tip + reader.NotYetBlocks }, true},
		// far above the tip: a hostile host's proof must not keep the
		// reader waiting for ever
		{"past-the-bound", func(f fixture) uint32 { return f.W.Tip + reader.NotYetBlocks + 1 }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			r := f.reader()
			at := borgrec.Outpoint(borgrec.Txid(f.A.Tx[0]), borgrec.VoutToken)
			r.Spends = swapSpends{Spends: r.Spends, at: at, tx: withProof(t, f.A.Tx[1], c.height(f))}
			f.W.Withhold(f.A.Tip())
			_, err := r.Read(ctx, f.A.Hall, f.A.Origin)
			if !errors.Is(err, reader.ErrUnverified) || errors.Is(err, reader.ErrNotYet) != c.notYet || errors.Is(err, reader.ErrNoAnswer) {
				t.Fatalf("got %v, want not yet %v", err, c.notYet)
			}
		})
	}
}

// failingHost fails every question by txid, as a host that is down.
type failingHost struct{ reader.Host }

func (failingHost) Transactions(context.Context, [][32]byte) ([]*transaction.Transaction, error) {
	return nil, errors.New("connection refused")
}

// A host that does not answer is no answer (exit 2 in borg), not a wait.
func TestHostDownIsNoAnswer(t *testing.T) {
	f := newFixture(t)
	r := f.reader()
	r.Hosts = []reader.Host{failingHost{f.W.Host()}}
	f.W.Withhold(f.A.Tip())
	_, err := r.Read(ctx, f.A.Hall, f.A.Origin)
	if !errors.Is(err, reader.ErrUnverified) || !errors.Is(err, reader.ErrNoAnswer) || errors.Is(err, reader.ErrNotYet) {
		t.Fatalf("got %v", err)
	}
}

// An origin answered unspent by a stale source is unverified, not "no
// organization".
func TestStaleNoOrg(t *testing.T) {
	f := newFixture(t)
	f.W.Lag = 4
	if _, err := f.reader().Read(ctx, f.A.Hall, borgrec.Outpoint(v2.Label("nothing"), 0)); !errors.Is(err, reader.ErrUnverified) {
		t.Fatalf("got %v", err)
	}
}

// An entry whose qualifier its carrier's fields do not give commits
// nothing: alice's grant under another issuer's roll qualifier.
func TestEntryUnderAnotherQualifier(t *testing.T) {
	f := newFixture(t)
	granted := f.E["grant/alice"]
	moved := borgrec.Entry{Commitment: granted.Commitment, Qualifier: borgrec.RollQualifier(dev.Pub())}
	f.A.Step(dev, nil, []borgrec.Entry{granted})
	f.A.Step(dev, []borgrec.Entry{moved}, nil)
	o := f.read(t, f.reader())
	for i := 0; i < 2; i++ { // the second asks the reader's cache
		if m, err := o.Member(ctx, v2.Alice.Pub()); err != nil || m {
			t.Fatalf("read %d: member %v %v", i, m, err)
		}
	}
}

// A spending transaction without a Merkle path is no answer.
func TestSpendWithoutProof(t *testing.T) {
	f := newFixture(t)
	r := f.reader()
	bare, err := transaction.NewTransactionFromBytes(f.A.Tx[1].Bytes())
	if err != nil {
		t.Fatal(err)
	}
	r.Spends = swapSpends{Spends: r.Spends, at: borgrec.Outpoint(borgrec.Txid(f.A.Tx[0]), borgrec.VoutToken), tx: bare}
	f.W.Withhold(f.A.Tip())
	if _, err := r.Read(ctx, f.A.Hall, f.A.Origin); !errors.Is(err, reader.ErrUnverified) {
		t.Fatalf("got %v", err)
	}
}

// A walk whose spine stops short of a held root step is a rollback, even
// when the spend source now shows that root step's anchor unspent.
func TestRollbackOfRootStep(t *testing.T) {
	f := newFixture(t)
	r := f.reader()
	f.A.RootStep([]borgrec.Entry{f.E["bind/alice"]}, nil)
	if o := f.read(t, r); len(o.Walk.Spine) != 2 {
		t.Fatalf("spine %d", len(o.Walk.Spine))
	}
	g := newFixture(t) // the same chain without the root step
	r2 := g.reader()
	r2.Memory = r.Memory
	if _, err := r2.Read(ctx, g.A.Hall, g.A.Origin); !errors.Is(err, reader.ErrRollback) {
		t.Fatalf("got %v", err)
	}
	if h, _ := r.Memory.Held(f.A.Hall, f.A.Origin); len(h.Spine) != 2 {
		t.Fatal("the held spine shrank")
	}
}

// misattributed names, for one outpoint, a mined transaction that does not
// spend it.
type misattributed struct {
	reader.Spends
	o    [borgrec.OriginLen]byte
	with [32]byte
}

func (m misattributed) Spend(ctx context.Context, o [borgrec.OriginLen]byte) (reader.Spend, error) {
	if o == m.o {
		return reader.Spend{Spent: true, Txid: m.with}, nil
	}
	return m.Spends.Spend(ctx, o)
}

// A spender that does not spend the outpoint is no answer: here the source
// names the step as the spender of the first token's anchor.
func TestMisattributedSpender(t *testing.T) {
	f := newFixture(t)
	f.A.RootStep([]borgrec.Entry{f.E["bind/alice"]}, nil)
	r := f.reader()
	r.Spends = misattributed{Spends: r.Spends, o: borgrec.Outpoint(borgrec.Txid(f.A.Tx[0]), borgrec.VoutAnchor), with: borgrec.Txid(f.A.Tx[1])}
	if o, err := r.Read(ctx, f.A.Hall, f.A.Origin); !errors.Is(err, reader.ErrUnverified) || errors.Is(err, reader.ErrNotYet) || o.Status != borgrec.StatusUnverified {
		t.Fatalf("got %v", err)
	}
	// The origin itself, misattributed to a transaction that does not
	// spend it.
	r.Spends = misattributed{Spends: f.W.Spends(), o: f.A.Origin, with: borgrec.Txid(f.A.Tx[1])}
	if _, err := r.Read(ctx, f.A.Hall, f.A.Origin); !errors.Is(err, reader.ErrUnverified) || errors.Is(err, reader.ErrNotYet) {
		t.Fatalf("origin: %v", err)
	}
}

// Reads that finish out of order never put back a shorter walk; a walk
// that parts from the held one (a recovery) does replace it.
func TestHoldNeverShortens(t *testing.T) {
	m := reader.NewMemMemory()
	a, b, c, x := v2.Label("a"), v2.Label("b"), v2.Label("c"), v2.Label("x")
	long := reader.Held{Spine: [][32]byte{a, b}, Steps: [][32]byte{c}, Tip: c}
	for _, short := range []reader.Held{
		{Spine: [][32]byte{a}, Tip: a},
		{Spine: [][32]byte{a, b}, Tip: b},
		long,
	} {
		if err := m.Hold(v2.Hall, f0, long); err != nil {
			t.Fatal(err)
		}
		if err := m.Hold(v2.Hall, f0, short); err != nil {
			t.Fatal(err)
		}
		if h, _ := m.Held(v2.Hall, f0); h.Tip != c {
			t.Fatalf("held %x after %x", h.Tip[:2], short.Tip[:2])
		}
	}
	rec := reader.Held{Spine: [][32]byte{a, x}, Tip: x}
	if err := m.Hold(v2.Hall, f0, rec); err != nil {
		t.Fatal(err)
	}
	if h, _ := m.Held(v2.Hall, f0); h.Tip != x {
		t.Fatal("a recovery did not replace the held walk")
	}
	if !reader.Extends(reader.Held{Spine: [][32]byte{a}}, long) || reader.Extends(long, reader.Held{Spine: [][32]byte{a}}) ||
		reader.Extends(reader.Held{Spine: [][32]byte{a, b}, Steps: [][32]byte{x}}, long) ||
		!reader.Extends(reader.Held{Spine: [][32]byte{a}, Steps: [][32]byte{x}}, long) {
		t.Fatal("Extends")
	}
}

var f0 = borgrec.Outpoint(v2.Label("origin"), 0)

// The final answers live in Memory: a new Reader on the same Memory (a
// restart) does not ask for them again.
func TestFinalSurvivesRestart(t *testing.T) {
	f := newFixture(t)
	f.A.Height = 2000
	f.A.RootStep(nil, nil)
	f.W.Tip = 2000 + 1008
	r := f.reader()
	before := f.W.Asked
	f.read(t, r)
	first := f.W.Asked - before
	r2 := f.reader()
	r2.Memory = r.Memory
	before = f.W.Asked
	f.read(t, r2)
	if again := f.W.Asked - before; again != first-1 {
		t.Fatalf("a restarted reader asked %d, first %d", again, first)
	}
}

// recorder notes every outpoint asked.
type recorder struct {
	reader.Spends
	asked map[[borgrec.OriginLen]byte]bool
}

func (r recorder) Spend(ctx context.Context, o [borgrec.OriginLen]byte) (reader.Spend, error) {
	r.asked[o] = true
	return r.Spends.Spend(ctx, o)
}

// A kind 2 binding of a role with no definition, or of a role over the
// cap, costs no read of the organization it names.
func TestKind2Pruned(t *testing.T) {
	f := newFixture(t)
	ghost := borgrec.OrgRef{Hall: f.B.Hall, Origin: borgrec.Outpoint(v2.Label("ghost"), 0)}
	add := []borgrec.Entry{f.A.Policy(v2.Root, borgrec.Policy{Kind: borgrec.KindOrgBinding, Role: "ghost", ToOrg: &ghost})}
	crowd := []borgrec.OrgRef{}
	add = append(add, f.A.Policy(v2.Root, borgrec.Policy{Kind: borgrec.KindDefinition, Role: "crowd", Permissions: []string{"bweb/page/read"}}))
	for i := 0; i < 9; i++ {
		ref := borgrec.OrgRef{Hall: f.B.Hall, Origin: borgrec.Outpoint(v2.Label("crowd/%d", i), 0)}
		crowd = append(crowd, ref)
		add = append(add, f.A.Policy(v2.Root, borgrec.Policy{Kind: borgrec.KindOrgBinding, Role: "crowd", ToOrg: &ref}))
	}
	f.A.Step(dev, add, nil)
	r := f.reader()
	rec := recorder{Spends: r.Spends, asked: map[[borgrec.OriginLen]byte]bool{}}
	r.Spends = rec
	o := f.read(t, r)
	if got := effective(t, o, v2.Carol); got != "[bweb/page/read]" {
		t.Fatalf("carol: %s", got)
	}
	if rec.asked[ghost.Origin] {
		t.Fatal("read an organization bound to a role with no definition")
	}
	for _, c := range crowd {
		if rec.asked[c.Origin] {
			t.Fatal("read an organization bound to a role over the cap")
		}
	}
	if !rec.asked[f.B.Origin] {
		t.Fatal("did not read B")
	}
}

func TestFinalNeverChanges(t *testing.T) {
	m := reader.NewMemMemory()
	o := borgrec.Outpoint(v2.Label("p"), 2)
	if err := m.SetFinal(o, [32]byte{}, false); err != nil {
		t.Fatal(err)
	}
	if err := m.SetFinal(o, v2.Label("x"), true); err != nil {
		t.Fatal(err)
	}
	if by, spent, ok := m.Final(o); !ok || spent || by != ([32]byte{}) {
		t.Fatal("a final answer changed")
	}
}

// A kind 2 binding whose role's definition no host answers costs no read.
func TestKind2UndefinedNoRead(t *testing.T) {
	f := newFixture(t)
	f.W.HideCarrier(f.E["def/partner"].Commitment)
	r := f.reader()
	rec := recorder{Spends: r.Spends, asked: map[[borgrec.OriginLen]byte]bool{}}
	r.Spends = rec
	o := f.read(t, r)
	if got := effective(t, o, v2.Carol); got != "[]" {
		t.Fatalf("carol: %s", got)
	}
	if rec.asked[f.B.Origin] {
		t.Fatal("read B for a role whose definition is missing")
	}
}

// Spec 10: a grant without a reveal counts only in an opaque organization.
// Carol's grant in B (opaque) has none and counts; the thief's in A
// (transparent) has none and does not.
func TestUnrevealedGrant(t *testing.T) {
	f := newFixture(t)
	r := f.reader()
	a := f.read(t, r)
	if a.Walk.TipOrg.Opaque {
		t.Fatal("A is transparent")
	}
	if m, err := a.Member(ctx, v2.Thief.Pub()); err != nil || m {
		t.Fatalf("thief in A: %v %v", m, err)
	}
	b, err := r.Read(ctx, f.B.Hall, f.B.Origin)
	if err != nil || !b.Walk.TipOrg.Opaque {
		t.Fatalf("B: %v", err)
	}
	if m, err := b.Member(ctx, v2.Carol.Pub()); err != nil || !m {
		t.Fatalf("carol in B: %v %v", m, err)
	}
	if m, err := b.Member(ctx, dave.Pub()); err != nil || !m {
		t.Fatalf("a revealed grant in an opaque org: %v %v", m, err)
	}
}
