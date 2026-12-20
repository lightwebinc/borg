package state2

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bsv-blockchain/go-sdk/transaction"
)

func tx(n uint32) *transaction.Transaction {
	t := transaction.NewTransaction()
	t.LockTime = n
	return t
}

func open(t *testing.T, p string) *Journal {
	t.Helper()
	j, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestFoldAndReopen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "j")
	j := open(t, p)
	a, b := tx(1), tx(2)
	if err := j.Add(Entry{Kind: KindToken, Hall: "h", Origin: "o"}, a); err != nil {
		t.Fatal(err)
	}
	if err := j.Add(Entry{Kind: KindToken, Hall: "h", Origin: "o"}, a); err != nil {
		t.Fatal(err)
	}
	if err := j.Add(Entry{Kind: KindToken, Hall: "h", Origin: "o"}, b); err != nil {
		t.Fatal(err)
	}
	if err := j.Mark(a.TxID().String(), Mined, 7); err != nil {
		t.Fatal(err)
	}
	if err := j.Mark(b.TxID().String(), Void, 0); err != nil {
		t.Fatal(err)
	}
	if err := j.Mark("nope", Sent, 0); err == nil {
		t.Fatal("marked a transaction never journaled")
	}
	// mined, and the hosts never took it: still to go to them
	if u := j.Unsent(); len(u) != 1 || u[0].Txid != a.TxID().String() {
		t.Fatalf("unsent %v, want the unhosted mined token", u)
	}
	if err := j.MarkHosted(a.TxID().String(), ""); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	j = open(t, p)
	defer func() { _ = j.Close() }()
	e, got, ok := j.Get(a.TxID().String())
	if !ok || e.Status != Mined || e.Height != 7 || !e.Hosted || got.TxID().String() != a.TxID().String() {
		t.Fatalf("after reopen: %+v %v", e, ok)
	}
	if sp := j.Spine("h", "o"); len(sp) != 1 {
		t.Fatalf("spine keeps void tokens: %v", sp)
	}
	if len(j.Unsent()) != 0 {
		t.Fatal("unsent after mined and void")
	}
}

// TestTornTail: a last line with no newline is cut off, and the next
// write lands on a clean line.
func TestTornTail(t *testing.T) {
	p := filepath.Join(t.TempDir(), "j")
	j := open(t, p)
	if err := j.Add(Entry{Kind: KindTree, Issuer: "i"}, tx(1)); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`{"kind":"tree","txid":"ab` + strings.Repeat("c", 600))
	_ = f.Close()
	j = open(t, p)
	if err := j.Add(Entry{Kind: KindTree, Issuer: "i"}, tx(2)); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	j = open(t, p)
	defer func() { _ = j.Close() }()
	if n := len(j.Trees("i")); n != 2 {
		t.Fatalf("%d trees after a torn tail and a write, want 2", n)
	}
}

// TestCorrupt: a bad line that is not the last is an error, not a skip.
func TestCorrupt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "j")
	if err := os.WriteFile(p, []byte("not json\n{\"txid\":\"aa\",\"status\":\"built\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("got %v, want ErrCorrupt", err)
	}
}

func TestUsedVouts(t *testing.T) {
	j := open(t, filepath.Join(t.TempDir(), "j"))
	defer func() { _ = j.Close() }()
	for i, v := range []uint32{3, 0, 1} {
		vv := v
		if err := j.Add(Entry{Kind: KindCarrier, Tree: "t", Vout: &vv}, tx(uint32(10+i))); err != nil {
			t.Fatal(err)
		}
	}
	got := j.UsedVouts("t")
	if len(got) != 3 || got[0] != 0 || got[1] != 1 || got[2] != 3 {
		t.Fatalf("%v", got)
	}
}

// TestReleaseAndReserveAgain: a released output can be reserved again; a
// carrier's entry consumes a reservation, which then cannot be released.
func TestReleaseAndReserveAgain(t *testing.T) {
	j := open(t, filepath.Join(t.TempDir(), "j"))
	defer func() { _ = j.Close() }()
	if err := j.Reserve("i", "t", 0); err != nil {
		t.Fatal(err)
	}
	if err := j.Reserve("i", "t", 0); err == nil {
		t.Fatal("reserved twice")
	}
	if err := j.Release("t", 0, "x"); err != nil {
		t.Fatal(err)
	}
	if j.Reserved("t", 0) || len(j.UsedVouts("t")) != 0 {
		t.Fatal("a released output still held")
	}
	if err := j.Reserve("i", "t", 0); err != nil {
		t.Fatalf("reserve after release: %v", err)
	}
	v := uint32(0)
	if err := j.Add(Entry{Kind: KindCarrier, Tree: "t", Vout: &v}, tx(99)); err != nil {
		t.Fatal(err)
	}
	if j.Reserved("t", 0) {
		t.Fatal("a reservation a carrier took is still open")
	}
	if err := j.Release("t", 0, "late"); err == nil {
		t.Fatal("released an output a carrier took")
	}
}

// TestSpineInSeqOrder: a token journaled late (rebuilt) still takes its
// place by its record's sequence number.
func TestSpineInSeqOrder(t *testing.T) {
	j := open(t, filepath.Join(t.TempDir(), "j"))
	defer func() { _ = j.Close() }()
	for i, seq := range []uint64{0, 2, 1} {
		if err := j.Add(Entry{Kind: KindToken, Hall: "h", Origin: "o", Seq: seq}, tx(uint32(i+1))); err != nil {
			t.Fatal(err)
		}
	}
	sp := j.Spine("h", "o")
	for i, e := range sp {
		if e.Seq != uint64(i) {
			t.Fatalf("spine %v, want seq order", sp)
		}
	}
}

// TestNotWritten: a write refused before it began is ErrNotWritten; a
// failed fsync is not (the line may be on disk).
func TestNotWritten(t *testing.T) {
	j := open(t, filepath.Join(t.TempDir(), "j"))
	if err := j.Add(Entry{Kind: KindTree}, tx(1)); err != nil {
		t.Fatal(err)
	}
	file := j.f
	null, err := os.OpenFile("/dev/null", os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	j.f = null // writes go through, fsync fails
	err = j.Add(Entry{Kind: KindTree}, tx(2))
	if err == nil || errors.Is(err, ErrNotWritten) {
		t.Fatalf("fsync failure: %v, want an error that may have written", err)
	}
	// every later write is refused before it begins
	if err := j.Add(Entry{Kind: KindTree}, tx(3)); !errors.Is(err, ErrNotWritten) {
		t.Fatalf("after a bad fsync: %v", err)
	}
	j.f = file
	_ = null.Close()
	_ = j.Close()
	if err := j.Add(Entry{Kind: KindTree}, tx(4)); !errors.Is(err, ErrNotWritten) || !errors.Is(err, ErrClosed) {
		t.Fatalf("closed: %v", err)
	}
}

// TestOneWriter: a journal is open in one place at a time. A second Open,
// here or in another process, is ErrInUse until the first closes; then it
// opens, and the lines it appends follow the first's.
func TestOneWriter(t *testing.T) {
	if p := os.Getenv("STATE2_HOLD"); p != "" {
		// the other process: hold the journal until stdin closes
		j, err := Open(p)
		if err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.WriteString("held\n")
		_, _ = io.ReadAll(os.Stdin)
		_ = j.Close()
		os.Exit(0)
	}
	p := filepath.Join(t.TempDir(), "j")
	j := open(t, p)
	if err := j.Add(Entry{Kind: KindTree}, tx(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p); !errors.Is(err, ErrInUse) {
		t.Fatalf("second open here: %v, want ErrInUse", err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run", "^TestOneWriter$")
	cmd.Env = append(os.Environ(), "STATE2_HOLD="+p)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "held\n" {
		_ = in.Close()
		_ = cmd.Wait()
		t.Fatalf("the other process: %q %v", line, err)
	}
	if _, err := Open(p); !errors.Is(err, ErrInUse) {
		t.Fatalf("open while another process holds it: %v, want ErrInUse", err)
	}
	_ = in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the other process: %v", err)
	}
	j = open(t, p)
	defer func() { _ = j.Close() }()
	if err := j.Add(Entry{Kind: KindTree}, tx(2)); err != nil {
		t.Fatal(err)
	}
	if n := len(j.List(nil)); n != 2 {
		t.Fatalf("%d entries after reopen, want 2", n)
	}
}

// TestFinalVoid: a void made final keeps its note, leaves Unconfirmed at
// any tip (0 included) and stays final across a reopen; an entry not void
// cannot be made final, and a void undone (mined after all) is final no
// longer.
func TestFinalVoid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "j")
	j := open(t, p)
	a, b := tx(1), tx(2)
	for _, x := range []*transaction.Transaction{a, b} {
		if err := j.Add(Entry{Kind: KindToken, Hall: "h", Origin: "o", Status: Broadcast}, x); err != nil {
			t.Fatal(err)
		}
	}
	ia, ib := a.TxID().String(), b.TxID().String()
	if err := j.MarkFinal(ia); err == nil {
		t.Fatal("a broadcast entry made final")
	}
	for _, id := range []string{ia, ib} {
		if err := j.MarkVoid(id, "spent by w", 50); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(j.Unconfirmed(0)); n != 2 {
		t.Fatalf("unconfirmed %d, want both voids", n)
	}
	if err := j.MarkFinal(ia); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	j = open(t, p)
	defer func() { _ = j.Close() }()
	e, _, _ := j.Get(ia)
	if !e.Final || e.Status != Void || e.Note != "spent by w" {
		t.Fatalf("after reopen %+v", e)
	}
	for _, tip := range []uint32{0, 60} {
		if u := j.Unconfirmed(tip); len(u) != 1 || u[0].Txid != ib {
			t.Fatalf("unconfirmed at %d: %v, want the void not final", tip, u)
		}
	}
	if err := j.Mark(ia, Mined, 51); err != nil {
		t.Fatal(err)
	}
	if e, _, _ := j.Get(ia); e.Final || e.Status != Mined {
		t.Fatalf("a void undone: %+v", e)
	}
}
