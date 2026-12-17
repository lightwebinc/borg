package borgrec_test

import (
	"crypto/sha256"
	"testing"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/vectors2"
)

func TestSetRoot(t *testing.T) {
	if borgrec.SetRoot(nil) != sha256.Sum256(nil) || borgrec.EmptyRoot() != sha256.Sum256(nil) {
		t.Fatal("the empty root is SHA-256 of nothing")
	}
	// One entry: the RFC 6962 leaf hash of commitment || qualifier.
	e := borgrec.Entry{Commitment: label("a"), Qualifier: []byte{9, 9}}
	leaf := sha256.Sum256(append([]byte{0}, e.Leaf()...))
	if borgrec.SetRoot([]borgrec.Entry{e}) != leaf {
		t.Fatal("one leaf")
	}
	// Two: the node hash of the two leaf hashes, ascending by commitment
	// whatever order they are given in.
	f := borgrec.Entry{Commitment: label("b")}
	lo, hi := e, f
	if string(lo.Commitment[:]) > string(hi.Commitment[:]) {
		lo, hi = hi, lo
	}
	l1, l2 := sha256.Sum256(append([]byte{0}, lo.Leaf()...)), sha256.Sum256(append([]byte{0}, hi.Leaf()...))
	node := sha256.Sum256(append(append([]byte{1}, l1[:]...), l2[:]...))
	if borgrec.StateOf([]borgrec.Entry{f, e}).Root() != node || borgrec.StateOf([]borgrec.Entry{e, f}).Root() != node {
		t.Fatal("two leaves")
	}
	// The qualifier is in the leaf: the same commitment under another
	// qualifier is another root.
	g := borgrec.Entry{Commitment: e.Commitment, Qualifier: []byte{9, 8}}
	if borgrec.SetRoot([]borgrec.Entry{g}) == leaf {
		t.Fatal("the qualifier is not hashed")
	}
}

func TestFold(t *testing.T) {
	a := borgrec.Entry{Commitment: label("a"), Qualifier: borgrec.RollQualifier(vectors2.Root.Pub())}
	b := borgrec.Entry{Commitment: label("b"), Qualifier: borgrec.RollQualifier(vectors2.Root.Pub())}
	f1, s1 := vectors2.Apply(borgrec.State{}, []borgrec.Entry{a}, nil)
	got, ok := borgrec.Fold(borgrec.State{}, &f1)
	if !ok || got.Root() != s1.Root() || len(got) != 1 {
		t.Fatal("an add folds")
	}
	f2, s2 := vectors2.Apply(s1, []borgrec.Entry{b}, []borgrec.Entry{a})
	if got, ok = borgrec.Fold(s1, &f2); !ok || got.Root() != s2.Root() {
		t.Fatal("a swap folds")
	}
	for name, f := range map[string]borgrec.SetField{
		"add of a held entry":       {Count: 1, Root: s1.Root(), Add: []borgrec.Entry{a}},
		"remove of an absent entry": {Count: 1, Root: s1.Root(), Remove: []borgrec.Entry{b}},
		"remove under a qualifier":  {Count: 0, Root: borgrec.EmptyRoot(), Remove: []borgrec.Entry{{Commitment: a.Commitment, Qualifier: borgrec.RollQualifier(vectors2.Thief.Pub())}}},
		"wrong count":               {Count: 3, Root: s2.Root(), Add: []borgrec.Entry{b}, Remove: []borgrec.Entry{a}},
		"wrong root":                {Count: 1, Root: label("x"), Add: []borgrec.Entry{b}, Remove: []borgrec.Entry{a}},
		"no change, another root":   {Count: 1, Root: label("x")},
		"no change, another count":  {Count: 2, Root: s1.Root()},
	} {
		got, ok := borgrec.Fold(s1, &f)
		if ok || got.Root() != s1.Root() {
			t.Errorf("%s: folded", name)
		}
		if st, resolved := borgrec.Resolve(s1, &f); resolved || st != nil {
			t.Errorf("%s: resolved", name)
		}
	}
	// Nothing changed and the same root: folds.
	same := borgrec.SetField{Count: 1, Root: s1.Root()}
	if _, ok := borgrec.Fold(s1, &same); !ok {
		t.Fatal("an unchanged set folds")
	}
}

func TestRecoveryChoice(t *testing.T) {
	const n = 5000
	for _, c := range []struct {
		hasN, hasX bool
		x          uint32
		want       borgrec.Winner
	}{
		{false, false, 0, borgrec.WinNone},
		{true, false, 0, borgrec.WinRoot},
		{false, true, n, borgrec.WinRecovery},
		{true, true, n - 50, borgrec.WinRecovery},
		{true, true, n, borgrec.WinRecovery},
		{true, true, n + 1007, borgrec.WinRecovery},
		{true, true, n + 1008, borgrec.WinRoot},
		{true, true, n + 1009, borgrec.WinRoot},
	} {
		if got := borgrec.Choose(c.hasN, n, c.hasX, c.x); got != c.want {
			t.Errorf("N %v at %d, X %v at %d: %v", c.hasN, n, c.hasX, c.x, got)
		}
	}
	for _, c := range []struct {
		x, tip uint32
		want   bool
	}{
		{n + 10, n + 14, false},     // would win, 5 deep
		{n + 10, n + 15, true},      // would win, 6 deep
		{n + 1008, n + 1012, false}, // loses within 6 of the boundary, 5 deep
		{n + 1013, n + 1013, false}, // still within 6 of the boundary
		{n + 1013, n + 1018, true},
		{n + 1014, n + 1014, true}, // plainly loses: at once
	} {
		if got := borgrec.Settled(true, n, c.x, c.tip); got != c.want {
			t.Errorf("X at N+%d with the tip at N+%d: settled %v", c.x-n, c.tip-n, got)
		}
	}
	if borgrec.Settled(false, 0, n, n+4) || !borgrec.Settled(false, 0, n, n+5) {
		t.Error("a recovery token with no competitor waits 6 deep")
	}
	if borgrec.Final(n, n+1007) || !borgrec.Final(n, n+1008) {
		t.Error("an unspent recovery anchor is final 1,008 blocks above the successor")
	}
	if !borgrec.Fresh(100, 100) || !borgrec.Fresh(97, 100) || borgrec.Fresh(96, 100) || borgrec.Fresh(101, 100) {
		t.Error("fresh is at most 3 blocks behind the tip")
	}
}

func TestClassify(t *testing.T) {
	root := vectors2.Root.Pub()
	anchor, _ := borgrec.AnchorScript(root)
	for name, s := range map[string][]byte{
		"empty":               nil,
		"an unknown tag":      append(append([]byte(nil), anchor[:len(anchor)-2]...), 0x03, 0x75),
		"the reserved tag":    append(append([]byte(nil), anchor[:len(anchor)-2]...), 0x69, 0x75),
		"a trailing byte":     append(append([]byte(nil), anchor...), 0x51),
		"a missing OP_DROP":   anchor[:len(anchor)-1],
		"an uncompressed key": append([]byte{65}, anchor[1:]...),
	} {
		if k := borgrec.Classify(s); k != borgrec.KindNone {
			t.Errorf("%s classifies as %q", name, k)
		}
	}
}
