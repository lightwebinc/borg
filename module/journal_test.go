package module

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lightwebinc/borg/index"
)

// The journal's group commit (BORG_JOURNAL_SYNC_MS): lines in the file at
// once and in order, fsynced together off the caller's path, a process
// crash losing nothing, Close flushing, a failed fsync failing closed.

func sLine(i int) Line {
	return Line{Kind: index.LineDrop, Commitment: fmt.Sprintf("%064x", i+1), At: int64(1_700_000_000 + i)}
}

// same compares two lines by their bytes.
func same(t *testing.T, a, b Line) bool {
	t.Helper()
	x, err := a.Encode()
	if err != nil {
		t.Fatal(err)
	}
	y, err := b.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return string(x) == string(y)
}

// countingSyncs makes j count its fsyncs, each still a real one.
func countingSyncs(j *FileJournal) *atomic.Int64 {
	var n atomic.Int64
	j.fsync = func(f *os.File) error {
		n.Add(1)
		return f.Sync()
	}
	return &n
}

func loadAll(t *testing.T, d string) []Line {
	t.Helper()
	lines, err := (&FileJournal{Path: filepath.Join(d, JournalFile)}).Load()
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// TestJournalLoad: a line of another kind stops the load; a last line cut
// short is cut off.
func TestJournalLoad(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, JournalFile), []byte(`{"kind":"c","at":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&FileJournal{Path: filepath.Join(d, JournalFile)}).Load(); err == nil || !strings.Contains(err.Error(), "not a borg line") {
		t.Fatalf("%v", err)
	}
	want, _ := sLine(0).Encode()
	want = append(want, '\n')
	if err := os.WriteFile(filepath.Join(d, JournalFile), append(append([]byte(nil), want...), []byte(`{"kind":"token","tx`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadAll(t, d); len(got) != 1 {
		t.Fatalf("%d lines", len(got))
	}
	if b, _ := os.ReadFile(filepath.Join(d, JournalFile)); string(b) != string(want) {
		t.Fatalf("the cut line is left: %q", b)
	}
}

func TestJournalEveryLine(t *testing.T) {
	d := t.TempDir()
	j, _ := NewFileJournal(d)
	syncs := countingSyncs(j)
	for i := range 5 {
		if err := j.Append(sLine(i)); err != nil {
			t.Fatal(err)
		}
		if got := syncs.Load(); got != int64(i+1) {
			t.Fatalf("line %d: %d fsyncs, want one a line before Append returns", i, got)
		}
	}
	if j.armed || j.pending != 0 {
		t.Fatal("a window armed with SyncEvery zero")
	}
	_ = j.Close()
	if got := loadAll(t, d); len(got) != 5 {
		t.Fatalf("%d lines", len(got))
	}
}

func TestJournalGroupCommitOrder(t *testing.T) {
	d := t.TempDir()
	j, _ := NewFileJournal(d)
	j.SyncEvery = 2 * time.Millisecond
	syncs := countingSyncs(j)
	var covered atomic.Int64
	j.OnSync = func(lines int, _ time.Duration, err error) {
		if err != nil {
			t.Error(err)
		}
		covered.Add(int64(lines))
	}
	const n = 2000
	for i := range n {
		if err := j.Append(sLine(i)); err != nil {
			t.Fatal(err)
		}
		if i%250 == 0 {
			time.Sleep(3 * time.Millisecond)
		}
	}
	got := loadAll(t, d)
	if len(got) != n {
		t.Fatalf("%d lines in the file, want %d", len(got), n)
	}
	for i, l := range got {
		if !same(t, l, sLine(i)) {
			t.Fatalf("line %d is %+v", i, l)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for covered.Load() < n && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if covered.Load() != n {
		t.Fatalf("timed fsyncs covered %d of %d lines", covered.Load(), n)
	}
	if s := syncs.Load(); s < 1 || s >= n/4 {
		t.Fatalf("%d fsyncs for %d lines: not grouped", s, n)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
}

// The append path never waits for a timed fsync.
func TestJournalAppendDoesNotWaitForSync(t *testing.T) {
	d := t.TempDir()
	j, _ := NewFileJournal(d)
	j.SyncEvery = time.Millisecond
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	j.fsync = func(f *os.File) error {
		once.Do(func() { close(entered) })
		<-release
		return f.Sync()
	}
	if err := j.Append(sLine(0)); err != nil {
		t.Fatal(err)
	}
	<-entered
	done := make(chan error, 1)
	go func() { done <- j.Append(sLine(1)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Append waited for the fsync in flight")
	}
	close(release)
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if got := loadAll(t, d); len(got) != 2 || !same(t, got[1], sLine(1)) {
		t.Fatalf("%+v", got)
	}
}

// A process that dies with lines still waiting for their fsync loses none
// of them. The child is this test binary, killed by SIGKILL mid-window.
func TestJournalCrashKeepsWrittenLines(t *testing.T) {
	if d := os.Getenv("BORG_JOURNAL_CRASH_DIR"); d != "" {
		j, _ := NewFileJournal(d)
		j.SyncEvery = time.Hour
		j.fsync = func(*os.File) error { return errors.New("no fsync in the crash child") }
		for i := range 300 {
			if err := j.Append(sLine(i)); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(3)
			}
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		time.Sleep(time.Minute)
		os.Exit(4)
	}
	d := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestJournalCrashKeepsWrittenLines$", "-test.count=1")
	cmd.Env = append(os.Environ(), "BORG_JOURNAL_CRASH_DIR="+d)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("the child was not killed: %v %s", err, out)
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("the child ended %v: %s", err, out)
	}
	got := loadAll(t, d)
	if len(got) != 300 {
		t.Fatalf("%d lines survived the crash, want 300", len(got))
	}
	for i, l := range got {
		if !same(t, l, sLine(i)) {
			t.Fatalf("line %d is %+v", i, l)
		}
	}
}

func TestJournalCloseFlushes(t *testing.T) {
	d := t.TempDir()
	j, _ := NewFileJournal(d)
	j.SyncEvery = time.Hour
	syncs := countingSyncs(j)
	var timed atomic.Int64
	j.OnSync = func(int, time.Duration, error) { timed.Add(1) }
	for i := range 4 {
		if err := j.Append(sLine(i)); err != nil {
			t.Fatal(err)
		}
	}
	if syncs.Load() != 0 || !j.armed || j.pending != 4 {
		t.Fatalf("fsyncs %d armed %v pending %d", syncs.Load(), j.armed, j.pending)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if syncs.Load() != 1 || j.pending != 0 || j.armed || j.timer != nil || j.f != nil {
		t.Fatalf("fsyncs %d pending %d armed %v", syncs.Load(), j.pending, j.armed)
	}
	j.timedSync()
	if timed.Load() != 0 {
		t.Fatal("a timed fsync after Close")
	}
	if err := j.Append(sLine(4)); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil || syncs.Load() != 2 {
		t.Fatal(err, syncs.Load())
	}
	if got := loadAll(t, d); len(got) != 5 {
		t.Fatalf("%d lines", len(got))
	}
}

func TestJournalFailsClosedAfterAFailedSync(t *testing.T) {
	d := t.TempDir()
	j, _ := NewFileJournal(d)
	j.SyncEvery = time.Hour
	boom := errors.New("disk full")
	j.fsync = func(*os.File) error { return boom }
	if err := j.Append(sLine(0)); err != nil {
		t.Fatal(err)
	}
	j.timedSync()
	j.fsync = func(f *os.File) error { return f.Sync() }
	if err := j.Append(sLine(1)); !errors.Is(err, boom) {
		t.Fatalf("an Append after a failed fsync: %v", err)
	}
	if err := j.Sync(); !errors.Is(err, boom) {
		t.Fatalf("a Sync after a failed fsync: %v", err)
	}
	if got := loadAll(t, d); len(got) != 1 {
		t.Fatalf("%d lines: nothing is written once broken", len(got))
	}
}

func TestJournalEveryLineFailsClosed(t *testing.T) {
	j, _ := NewFileJournal(t.TempDir())
	boom := errors.New("eio")
	j.fsync = func(*os.File) error { return boom }
	if err := j.Append(sLine(0)); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	j.fsync = func(f *os.File) error { return f.Sync() }
	if err := j.Append(sLine(1)); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
}

// A write cut short is cut back off the file, so the next line starts on
// its own.
func TestJournalPartialWriteCutOff(t *testing.T) {
	d := t.TempDir()
	j, _ := NewFileJournal(d)
	if err := j.Append(sLine(0)); err != nil {
		t.Fatal(err)
	}
	j.write = func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, errors.New("no space")
	}
	if err := j.Append(sLine(1)); err == nil {
		t.Fatal("a short write reported no error")
	}
	j.write = nil
	if err := j.Append(sLine(2)); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	got := loadAll(t, d)
	if len(got) != 2 || !same(t, got[0], sLine(0)) || !same(t, got[1], sLine(2)) {
		t.Fatalf("%d lines", len(got))
	}
}

// A mounted module's journal takes the configured window and counts its
// lines and syncs.
