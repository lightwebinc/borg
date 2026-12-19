package reader_test

import (
	"bytes"
	"errors"
	"sort"
	"strings"
	"testing"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/readertest"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
	"github.com/lightwebinc/borg/reader"
)

// wrapsTo builds the entries of a wrap record of epoch e of group id in
// org a, from issuer to each member, of key k.
func wrapsTo(t *testing.T, a *readertest.Org, issuer v2.Party, id [borgrec.GroupIDLen]byte, e uint64, commitment, k [32]byte, members ...v2.Party) borgrec.WrapRecord {
	t.Helper()
	eid := borgrec.EpochID(a.Hall, a.Origin, id, uint32(e), commitment)
	sort.Slice(members, func(i, j int) bool { return bytes.Compare(members[i].Pub(), members[j].Pub()) < 0 })
	w := borgrec.WrapRecord{Group: id, Epoch: e, EpochID: eid}
	for i, m := range members {
		iv := v2.Label("open-test/iv/%d/%s", i, m.Name)
		entry, err := borgrec.WrapWithIV(issuer.Priv, m.Priv.PubKey(), eid, uint32(e), k, iv)
		if err != nil {
			t.Fatal(err)
		}
		w.Entries = append(w.Entries, entry)
	}
	return w
}

// groupFixture is the reader fixture plus a third record of the team, in
// epoch 0, that adds dave and names a wrap of the epoch key to bob and eve.
type groupFixture struct {
	fixture
	k    [32]byte
	wrap [32]byte
}

func newGroupFixture(t *testing.T, wrapKey func(k [32]byte) [32]byte) groupFixture {
	t.Helper()
	f := newFixture(t)
	a := f.A
	k := a.EpochKey(team, 0)
	g1 := a.GroupRecord(team, 1, 0, 0, f.E["group/0"].Commitment, [][]byte{v2.Bob.Pub()}, [][]byte{readertest.Eve.Pub(), v2.Thief.Pub()}, nil)
	wk := k
	if wrapKey != nil {
		wk = wrapKey(k)
	}
	w := wrapsTo(t, a, v2.Root, team, 0, g1.Commitment, wk, v2.Bob, readertest.Eve)
	wc := a.Wrap(v2.Root, w)
	g2 := a.GroupRecord(team, 2, 0, 0, f.E["group/1"].Commitment,
		[][]byte{v2.Bob.Pub(), readertest.Eve.Pub(), v2.Thief.Pub()}, [][]byte{readertest.Dave.Pub()}, nil)
	g2.Wraps = [][32]byte{wc}
	e2, _ := a.Group(v2.Root, g2)
	a.Step(readertest.Dev, []borgrec.Entry{e2}, nil)
	return groupFixture{fixture: f, k: k, wrap: wc}
}

func protoWallet(t *testing.T, p v2.Party) wallet.Interface {
	t.Helper()
	w, err := wallet.NewCompletedProtoWallet(p.Priv)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestOpen(t *testing.T) {
	f := newGroupFixture(t, nil)
	o := f.read(t, f.reader())
	got, err := o.Open(ctx, protoWallet(t, v2.Bob), v2.Bob.Pub(), team, 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got.Key != f.k || got.Wrap != f.wrap || got.Epoch != 0 || !bytes.Equal(got.Issuer, v2.Root.Pub()) {
		t.Fatalf("opened %+v", got)
	}
	want, _ := borgrec.ReceivingKey(f.k, f.A.Hall, f.A.Origin, team, 0)
	if !got.Receiving.PubKey().IsEqual(want.PubKey()) {
		t.Fatal("receiving key")
	}
	cur, err := o.OpenCurrent(ctx, protoWallet(t, v2.Bob), v2.Bob.Pub(), team)
	if err != nil || cur.Key != f.k || cur.Epoch != 0 {
		t.Fatalf("current: %v", err)
	}
	// Eve opens too; dave and the thief are members with no wrap; carol
	// is no member.
	if _, err := o.Open(ctx, protoWallet(t, readertest.Eve), readertest.Eve.Pub(), team, 0); err != nil {
		t.Fatalf("eve: %v", err)
	}
	for _, p := range []v2.Party{readertest.Dave, v2.Thief, v2.Carol} {
		if _, err := o.Open(ctx, protoWallet(t, p), p.Pub(), team, 0); !errors.Is(err, reader.ErrNoWrap) {
			t.Fatalf("%s: %v", p.Name, err)
		}
	}
	// Bob's key in someone else's wallet does not open.
	if _, err := o.Open(ctx, protoWallet(t, readertest.Eve), v2.Bob.Pub(), team, 0); !errors.Is(err, reader.ErrNoWrap) {
		t.Fatalf("wrong wallet: %v", err)
	}
	if _, err := o.Open(ctx, protoWallet(t, v2.Bob), v2.Bob.Pub(), team, 1); !errors.Is(err, reader.ErrNoEpoch) {
		t.Fatalf("no epoch 1: %v", err)
	}
}

func TestMissing(t *testing.T) {
	f := newGroupFixture(t, nil)
	o := f.read(t, f.reader())
	got, err := o.Missing(ctx, team)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]byte{readertest.Dave.Pub(), v2.Thief.Pub()}
	sort.Slice(want, func(i, j int) bool { return bytes.Compare(want[i], want[j]) < 0 })
	if len(got) != 2 || !bytes.Equal(got[0], want[0]) || !bytes.Equal(got[1], want[1]) {
		t.Fatalf("missing %x", got)
	}
}

// A wrap of a key that is not the epoch's opens to a scalar whose
// commitment is not the record's: refused, whoever wrapped it.
func TestOpenWrongKey(t *testing.T) {
	f := newGroupFixture(t, func([32]byte) [32]byte { return v2.Label("not the epoch key") })
	o := f.read(t, f.reader())
	if _, err := o.Open(ctx, protoWallet(t, v2.Bob), v2.Bob.Pub(), team, 0); !errors.Is(err, reader.ErrNoWrap) {
		t.Fatalf("got %v", err)
	}
}

// A wrap no host answers, or one no current record names, keys nothing.
func TestOpenWrapWithheld(t *testing.T) {
	f := newGroupFixture(t, nil)
	f.W.HideCarrier(f.wrap)
	o := f.read(t, f.reader())
	if _, err := o.Open(ctx, protoWallet(t, v2.Bob), v2.Bob.Pub(), team, 0); !errors.Is(err, reader.ErrNoWrap) {
		t.Fatalf("got %v", err)
	}
}

func TestOpenUnnamedWrap(t *testing.T) {
	f := newFixture(t)
	a := f.A
	k := a.EpochKey(team, 0)
	g1 := a.GroupRecord(team, 1, 0, 0, f.E["group/0"].Commitment, [][]byte{v2.Bob.Pub()}, [][]byte{readertest.Eve.Pub(), v2.Thief.Pub()}, nil)
	// Published, never named by a record.
	a.Wrap(v2.Root, wrapsTo(t, a, v2.Root, team, 0, g1.Commitment, k, v2.Bob))
	o := f.read(t, f.reader())
	if _, err := o.Open(ctx, protoWallet(t, v2.Bob), v2.Bob.Pub(), team, 0); !errors.Is(err, reader.ErrNoWrap) {
		t.Fatalf("got %v", err)
	}
}

// A group whose records carry a receiving key that does not derive from
// the epoch key is refused once the key opens: nothing is sealed to it.
func TestOpenReceiveMismatch(t *testing.T) {
	f := newFixture(t)
	a := f.A
	id := v2.GroupID("open-bad-receive")
	k := a.EpochKey(id, 0)
	g0 := a.GroupRecord(id, 0, 0, 0, [32]byte{}, nil, [][]byte{v2.Bob.Pub()}, nil)
	other, _ := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{0x5a}, 32))
	g0.Receive = other.PubKey().Compressed()
	g0.Wraps = [][32]byte{a.Wrap(v2.Root, wrapsTo(t, a, v2.Root, id, 0, g0.Commitment, k, v2.Bob))}
	e0, _ := a.Group(v2.Root, g0)
	a.Step(readertest.Dev, []borgrec.Entry{e0}, nil)
	o := f.read(t, f.reader())
	if _, err := o.Open(ctx, protoWallet(t, v2.Bob), v2.Bob.Pub(), id, 0); !errors.Is(err, reader.ErrReceive) {
		t.Fatalf("got %v", err)
	}
}

func TestReceiving(t *testing.T) {
	f := newFixture(t)
	a := f.A
	id := v2.GroupID("open-aged")
	g0 := a.GroupRecord(id, 0, 0, 0, [32]byte{}, nil, [][]byte{v2.Bob.Pub()}, nil)
	g0.RotateEvery = 10
	e0, _ := a.Group(v2.Root, g0)
	a.Step(readertest.Dev, []borgrec.Entry{e0}, nil)
	began := f.W.Height(a.Tip())

	// Team has no schedule: its current receive, whatever its age.
	o := f.read(t, f.reader())
	got, err := o.Receiving(ctx, team)
	if err != nil || got.Epoch != 0 {
		t.Fatalf("team: %v", err)
	}
	want, _ := borgrec.ReceivingKey(a.EpochKey(team, 0), a.Hall, a.Origin, team, 0)
	if !got.Key.IsEqual(want.PubKey()) {
		t.Fatal("team receive")
	}

	for _, c := range []struct {
		tip uint32
		err error
	}{{began, nil}, {began + 10, nil}, {began + 11, reader.ErrEpochAge}} {
		f.W.Tip = c.tip
		o := f.read(t, f.reader())
		got, err := o.Receiving(ctx, id)
		if !errors.Is(err, c.err) || (err == nil && got.Began != began) || (err != nil && got != nil) {
			t.Fatalf("tip %d: %v %+v", c.tip, err, got)
		}
		if err != nil && !strings.Contains(err.Error(), "11 blocks old, past its limit of 10") {
			t.Fatalf("tip %d: %v", c.tip, err)
		}
	}
}

// A wrap a record names is current only under the record's own issuer: a
// wrap by another, named by the root's record, keys nothing.
func TestOpenWrapOfAnotherIssuer(t *testing.T) {
	f := newFixture(t)
	a := f.A
	k := a.EpochKey(team, 0)
	g1 := a.GroupRecord(team, 1, 0, 0, f.E["group/0"].Commitment, [][]byte{v2.Bob.Pub()}, [][]byte{readertest.Eve.Pub(), v2.Thief.Pub()}, nil)
	wc := a.Wrap(readertest.Dev, wrapsTo(t, a, readertest.Dev, team, 0, g1.Commitment, k, v2.Bob))
	g2 := a.GroupRecord(team, 2, 0, 0, f.E["group/1"].Commitment,
		[][]byte{v2.Bob.Pub(), readertest.Eve.Pub(), v2.Thief.Pub()}, [][]byte{readertest.Dave.Pub()}, nil)
	g2.Wraps = [][32]byte{wc}
	e2, _ := a.Group(v2.Root, g2)
	a.Step(readertest.Dev, []borgrec.Entry{e2}, nil)
	o := f.read(t, f.reader())
	if _, err := o.Open(ctx, protoWallet(t, v2.Bob), v2.Bob.Pub(), team, 0); !errors.Is(err, reader.ErrNoWrap) {
		t.Fatalf("got %v", err)
	}
}

// A wrap of another organization, named by a record here, keys nothing.
func TestOpenWrapOfAnotherOrg(t *testing.T) {
	f := newFixture(t)
	a, b := f.A, f.B
	k := a.EpochKey(team, 0)
	g1 := a.GroupRecord(team, 1, 0, 0, f.E["group/0"].Commitment, [][]byte{v2.Bob.Pub()}, [][]byte{readertest.Eve.Pub(), v2.Thief.Pub()}, nil)
	w := wrapsTo(t, a, v2.Root, team, 0, g1.Commitment, k, v2.Bob)
	wc := b.Wrap(v2.Root, w) // B's head, A's epoch id
	g2 := a.GroupRecord(team, 2, 0, 0, f.E["group/1"].Commitment,
		[][]byte{v2.Bob.Pub(), readertest.Eve.Pub(), v2.Thief.Pub()}, [][]byte{readertest.Dave.Pub()}, nil)
	g2.Wraps = [][32]byte{wc}
	e2, _ := a.Group(v2.Root, g2)
	a.Step(readertest.Dev, []borgrec.Entry{e2}, nil)
	o := f.read(t, f.reader())
	if _, err := o.Open(ctx, protoWallet(t, v2.Bob), v2.Bob.Pub(), team, 0); !errors.Is(err, reader.ErrNoWrap) {
		t.Fatalf("got %v", err)
	}
}

// An epoch with a schedule whose beginning is not on the path this read
// walks (it began in a step before a root step) is refused, however
// generous its schedule: its age cannot be read.
func TestReceivingAgeUnread(t *testing.T) {
	f := newFixture(t)
	a := f.A
	id := v2.GroupID("open-before-root-step")
	g0 := a.GroupRecord(id, 0, 0, 0, [32]byte{}, nil, [][]byte{v2.Bob.Pub()}, nil)
	g0.RotateEvery = 1 << 30
	e0, _ := a.Group(v2.Root, g0)
	a.Step(readertest.Dev, []borgrec.Entry{e0}, nil)
	a.RootStep(nil, nil)
	o := f.read(t, f.reader())
	if _, err := o.Receiving(ctx, id); !errors.Is(err, reader.ErrEpochAge) || !strings.Contains(err.Error(), "before a root step") {
		t.Fatalf("got %v", err)
	}
}
