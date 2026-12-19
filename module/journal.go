package module

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/lightwebinc/borg/index"
)

// JournalFile is the journal's file in the state directory. Version 2
// writes a file of its own: a version 1 journal is never read as one.
const JournalFile = "borg-v2.jsonl"

// Line is one journal line (index.Line): a token with its proof, a
// carrier, or a carrier dropped.
type Line = index.Line

// Journal is where the lines live. Append is durable when it returns or
// within the journal's sync window (FileJournal.SyncEvery).
type Journal interface {
	Load() ([]Line, error)
	Append(l Line) error
}

// MemoryJournal is a journal in memory, for tests and for a host that
// accepts losing it.
type MemoryJournal struct {
	mu    sync.Mutex
	Lines []Line
}

// Load implements Journal.
func (m *MemoryJournal) Load() ([]Line, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Line(nil), m.Lines...), nil
}

// Append implements Journal.
func (m *MemoryJournal) Append(l Line) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Lines = append(m.Lines, l)
	return nil
}

// FileJournal is the journal as a file, borg-v2.jsonl in a directory.
// Each line is written to the file before Append returns, so a process
// that dies loses nothing (the line is in the page cache). When it reaches
// the disk is SyncEvery: zero flushes each line before Append returns, as
// the TypeScript module does; more is a group commit, one fsync for every
// line written in the window, run by a timer off the caller's path, so a
// power loss loses at most the window (the posture of the engine's store,
// which syncs its write-ahead log on a timer). Close flushes. A last line
// cut short by a crash is cut off on load; any other line that does not
// parse stops the load, because a line silently skipped could let a dropped
// carrier be answered again.
type FileJournal struct {
	Path string
	// SyncEvery is the group commit window; zero syncs every line.
	SyncEvery time.Duration
	// OnSync, when set, is called after each timed fsync with the lines it
	// covered, how long it took and its error. It runs on the timer's
	// goroutine, holding no lock of the journal's.
	OnSync func(lines int, took time.Duration, err error)

	// syncMu orders fsyncs: one at a time, and Close waits for the one in
	// flight before it closes the file. Taken before mu, never after.
	syncMu sync.Mutex
	mu     sync.Mutex
	f      *os.File
	// pending counts the lines written since the last fsync began; armed is
	// whether a timed fsync is scheduled; broken is the first fsync or
	// write error the file could not be put back from. Once set, every
	// Append, Sync and Close fails: after a failed fsync the kernel may
	// have dropped the dirty pages, so a later fsync that succeeds proves
	// nothing about the lines before it.
	pending int
	armed   bool
	timer   *time.Timer
	broken  error
	// fsync is (*os.File).Sync; tests count or fail it.
	fsync func(*os.File) error
	// write is (*os.File).Write; tests cut it short.
	write func(*os.File, []byte) (int, error)
}

func (j *FileJournal) sync(f *os.File) error {
	if j.fsync != nil {
		return j.fsync(f)
	}
	return f.Sync()
}

// NewFileJournal makes the directory and names the file. The journal
// syncs every line until SyncEvery is set.
func NewFileJournal(dir string) (*FileJournal, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &FileJournal{Path: filepath.Join(dir, JournalFile)}, nil
}

// Load implements Journal.
func (j *FileJournal) Load() ([]Line, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	text, err := os.ReadFile(j.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if len(text) > 0 && text[len(text)-1] != '\n' {
		// A last line cut short by a crash was never acknowledged: cut it
		// off, so the next line starts on its own.
		keep := bytes.LastIndexByte(text, '\n') + 1
		if err := os.Truncate(j.Path, int64(keep)); err != nil {
			return nil, err
		}
		text = text[:keep]
	}
	var out []Line
	sc := bufio.NewScanner(bytes.NewReader(text))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	n := 0
	for sc.Scan() {
		n++
		raw := sc.Bytes()
		if len(raw) == 0 {
			continue
		}
		l, err := index.DecodeLine(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: line %d is not JSON", j.Path, n)
		}
		if l.Kind != index.LineToken && l.Kind != index.LineCarrier && l.Kind != index.LineDrop {
			return nil, fmt.Errorf("%s: line %d is not a borg line", j.Path, n)
		}
		out = append(out, l)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", j.Path, err)
	}
	return out, nil
}

// Append implements Journal: the line is in the file when it returns, and
// on disk too when SyncEvery is zero; otherwise a timed fsync takes it
// there within SyncEvery. An error of an earlier timed fsync is returned
// and every later one fails: the journal fails closed (broken).
func (j *FileJournal) Append(l Line) error {
	b, err := l.Encode()
	if err != nil {
		return err
	}
	b = append(b, '\n')
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		f, err := os.OpenFile(j.Path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		j.f = f
	}
	if j.broken != nil {
		return fmt.Errorf("journal: closed after an earlier failure: %w", j.broken)
	}
	// A write cut short leaves a line with no newline, which the next line
	// would run into: cut the file back to where this line began.
	off, err := j.f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	write := (*os.File).Write
	if j.write != nil {
		write = j.write
	}
	if _, err := write(j.f, b); err != nil {
		if terr := j.f.Truncate(off); terr != nil {
			j.broken = fmt.Errorf("a partial line could not be cut off: %w", terr)
		}
		return err
	}
	if j.SyncEvery <= 0 {
		if err := j.sync(j.f); err != nil {
			j.broken = err
			return err
		}
		return nil
	}
	j.pending++
	if !j.armed {
		j.armed = true
		j.timer = time.AfterFunc(j.SyncEvery, j.timedSync)
	}
	return nil
}

// timedSync is the group commit: one fsync for every line written since
// the last one began, outside the journal's lock, so Append goes on
// writing while it runs. A failed fsync breaks the journal: no later
// fsync is trusted to have kept the lines before it.
func (j *FileJournal) timedSync() {
	j.syncMu.Lock()
	j.mu.Lock()
	j.armed = false
	f, n := j.f, j.pending
	j.pending = 0
	j.mu.Unlock()
	if f == nil || n == 0 {
		j.syncMu.Unlock()
		return
	}
	start := time.Now()
	err := j.sync(f)
	took := time.Since(start)
	if err != nil {
		j.mu.Lock()
		if j.broken == nil {
			j.broken = err
		}
		j.mu.Unlock()
	}
	j.syncMu.Unlock()
	if j.OnSync != nil {
		j.OnSync(n, took, err)
	}
}

// Sync flushes every line written so far to disk now.
func (j *FileJournal) Sync() error {
	j.syncMu.Lock()
	defer j.syncMu.Unlock()
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.flushLocked()
}

// flushLocked fsyncs the open file when lines are pending. The caller holds
// syncMu and mu.
func (j *FileJournal) flushLocked() error {
	if j.broken != nil {
		return fmt.Errorf("journal: closed after an earlier failure: %w", j.broken)
	}
	if j.f == nil || j.pending == 0 {
		return nil
	}
	if err := j.sync(j.f); err != nil {
		j.broken = err
		return err
	}
	j.pending = 0
	return nil
}

// Close flushes what is pending and closes the file. A later Append opens
// it again.
func (j *FileJournal) Close() error {
	j.syncMu.Lock()
	defer j.syncMu.Unlock()
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.timer != nil {
		j.timer.Stop()
		j.timer = nil
	}
	j.armed = false
	if j.f == nil {
		return nil
	}
	err := j.flushLocked()
	if cerr := j.f.Close(); err == nil {
		err = cerr
	}
	j.f = nil
	return err
}
