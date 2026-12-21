// Package state2 is a borg version 2 home's spine: every transaction the
// engine builds, journaled before it is sent, and what became of it. It is
// an append-only file of JSON lines, one fsync per line; a torn last line
// (a crash mid-write) is cut off when the file is opened, and any other
// line that does not parse is an error, so nothing after it is lost
// silently.
//
// A home is used from one host at a time (it holds spend state).
package state2

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"

	"github.com/bsv-blockchain/go-sdk/transaction"
)

// Kinds of journaled transaction.
const (
	KindTree    = "tree"    // a chain or carrier funding tree (mined)
	KindToken   = "token"   // a token (mined)
	KindCarrier = "carrier" // a carrier (never mined; submitted to hosts)
	KindReserve = "reserve" // a tree output set aside for a carrier to come
	KindHalt    = "halt"    // a signer's spend of a token output that is no token (mined)
	KindReturn  = "return"  // fee coins paid back to the wallet (mined)
)

// Statuses, in order.
const (
	Built     = "built"     // journaled, not yet known to be sent
	Broadcast = "broadcast" // the network took it; the hosts not yet
	Sent      = "sent"      // the network and the hosts took it
	Mined     = "mined"     // in a block
	Void      = "void"      // will never count (spent elsewhere, refused)
)

// Entry is one journaled transaction.
type Entry struct {
	Kind   string  `json:"kind"`
	Hall   string  `json:"hall,omitempty"`
	Origin string  `json:"origin,omitempty"` // hex of the 36-byte origin
	Issuer string  `json:"issuer,omitempty"` // a tree's or carrier's key, hex
	Txid   string  `json:"txid"`
	Hex    string  `json:"hex,omitempty"` // the transaction; on its first line only
	Status string  `json:"status"`
	Vout   *uint32 `json:"vout,omitempty"` // a carrier: the tree output it spends
	Tree   string  `json:"tree,omitempty"` // a carrier: its tree's txid
	Height uint32  `json:"height,omitempty"`
	// Sources are the transactions a token's inputs spend (hex), sent to
	// the hosts with it; on its first line only.
	Sources []string `json:"sources,omitempty"`
	// Note says why an entry is void.
	Note string `json:"note,omitempty"`
	// At is the chain tip when the network last took it (broadcast).
	At uint32 `json:"at,omitempty"`
	// VoidAt is the chain tip when it was made void.
	VoidAt uint32 `json:"voidAt,omitempty"`
	// Seq is a token's record sequence number; on its first line only.
	Seq uint64 `json:"seq,omitempty"`
	// Hosted is set once a hall's hosts took it (or refused it for good):
	// a mined token not yet hosted is still to be sent to them.
	Hosted bool `json:"hosted,omitempty"`
	// Replaces is the txid this entry stands in for: a twin adopted, or a
	// successor rebuilt on new parents; on its first line only. It is how
	// a rebuild interrupted by a crash converges.
	Replaces string `json:"replaces,omitempty"`
	// Orphan is set on a void entry whose parent will never be mined: what
	// spends it is void too.
	Orphan bool `json:"orphan,omitempty"`
	// Final is set on a void entry the chain proves dead for good: an
	// input spent by another mined transaction, a replacement mined in
	// its place, or a parent that is final itself. A final void is no
	// longer asked about, and nothing waits on it.
	Final bool `json:"final,omitempty"`
}

// Journal is the home's spine file.
type Journal struct {
	mu   sync.Mutex
	path string
	f    *os.File
	// by txid, the latest line folded over the first
	txs   map[string]*Entry
	order []string
	bad   error
}

// ErrCorrupt is a line, other than a torn last one, that does not parse.
var ErrCorrupt = errors.New("state2: the journal has a line that does not parse")

// ErrInUse is a journal another process (or another Open in this one)
// has open: two writers would interleave their lines and each fold a
// journal the other changed under it.
var ErrInUse = errors.New("state2: the journal is open in another process")

// Open opens (or creates) the journal at path and holds it exclusively
// until Close: every borg process that writes a journal (a home's, an
// application home's spine) takes it, so two never write one at once.
// Lines are appended (O_APPEND).
func Open(path string) (*Journal, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lock(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	j := &Journal{path: path, txs: map[string]*Entry{}}
	good := 0
	for len(b[good:]) > 0 {
		nl := bytes.IndexByte(b[good:], '\n')
		if nl < 0 {
			break // torn last line
		}
		line := b[good : good+nl]
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil || e.Txid == "" {
			_ = f.Close()
			return nil, fmt.Errorf("%w at byte %d", ErrCorrupt, good)
		}
		j.fold(e)
		good += nl + 1
	}
	if err := f.Truncate(int64(good)); err != nil {
		_ = f.Close()
		return nil, err
	}
	j.f = f
	return j, nil
}

func (j *Journal) fold(e Entry) {
	old, ok := j.txs[e.Txid]
	if !ok {
		c := e
		j.txs[e.Txid] = &c
		j.order = append(j.order, e.Txid)
		return
	}
	if e.Status != "" {
		old.Status = e.Status
	}
	if e.Height != 0 {
		old.Height = e.Height
	}
	if old.Hex == "" {
		old.Hex = e.Hex
	}
	if e.Note != "" {
		old.Note = e.Note
	}
	if e.At != 0 {
		old.At = e.At
	}
	if e.VoidAt != 0 {
		old.VoidAt = e.VoidAt
	}
	if e.Hosted {
		old.Hosted = true
	}
	if e.Orphan {
		old.Orphan = true
	}
	if e.Final {
		old.Final = true
	}
	if e.Status != "" && e.Status != Void {
		old.Final = false // a void undone
	}
}

// Close closes the file.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return nil
	}
	err := j.f.Close()
	j.f = nil
	return err
}

// ErrClosed is a write to a closed journal.
var ErrClosed = errors.New("state2: the journal is closed")

// ErrNotWritten wraps a write that left nothing on disk: refused before
// it began, or cut back after it failed. An fsync failure is not one: the
// line may be on disk.
var ErrNotWritten = errors.New("state2: nothing written")

func (j *Journal) append(e Entry) error {
	if j.f == nil {
		return fmt.Errorf("%w: %w", ErrNotWritten, ErrClosed)
	}
	if j.bad != nil {
		return fmt.Errorf("%w: %w", ErrNotWritten, j.bad)
	}
	b, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotWritten, err)
	}
	st, err := j.f.Stat()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotWritten, err)
	}
	at := st.Size()
	if _, err := j.f.Write(append(b, '\n')); err != nil {
		if terr := j.f.Truncate(at); terr != nil {
			j.bad = fmt.Errorf("state2: a write failed and could not be cut back: %w", err)
			return j.bad
		}
		return fmt.Errorf("%w: %w", ErrNotWritten, err)
	}
	if err := j.f.Sync(); err != nil {
		// After a failed fsync the kernel may have dropped the page: refuse
		// every later write until the home is opened again.
		j.bad = fmt.Errorf("state2: fsync failed: %w", err)
		return j.bad
	}
	j.fold(e)
	return nil
}

// Add journals a transaction as built. Adding one already journaled is a
// no-op.
func (j *Journal) Add(e Entry, tx *transaction.Transaction) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	e.Txid = tx.TxID().String()
	if _, ok := j.txs[e.Txid]; ok {
		return nil
	}
	e.Hex = hex.EncodeToString(tx.Bytes())
	if e.Status == "" {
		e.Status = Built
	}
	return j.append(e)
}

// Mark records a new status (and a height, for Mined).
func (j *Journal) Mark(txid, status string, height uint32) error {
	return j.MarkNote(txid, status, height, "")
}

// MarkNote is Mark with a note (why an entry is void).
func (j *Journal) MarkNote(txid, status string, height uint32, note string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.txs[txid]; !ok {
		return fmt.Errorf("state2: %s is not journaled", txid)
	}
	return j.append(Entry{Txid: txid, Status: status, Height: height, Note: note, Hosted: status == Sent})
}

// MarkHosted records that a hall's hosts took txid (or refused it for
// good, with a note), its status unchanged.
func (j *Journal) MarkHosted(txid, note string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.txs[txid]; !ok {
		return fmt.Errorf("state2: %s is not journaled", txid)
	}
	return j.append(Entry{Txid: txid, Note: note, Hosted: true})
}

// MarkAt records a new status with the chain tip it was reached at (a
// broadcast).
func (j *Journal) MarkAt(txid, status string, at uint32) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.txs[txid]; !ok {
		return fmt.Errorf("state2: %s is not journaled", txid)
	}
	return j.append(Entry{Txid: txid, Status: status, At: at})
}

// VoidAge is the blocks after which a void is final: a void entry older
// than that is no longer asked about.
const VoidAge = 144

// MarkVoid makes an entry void, with why and the chain tip (0 when
// unknown: such a void is asked about until a tip is known).
func (j *Journal) MarkVoid(txid, note string, at uint32) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.txs[txid]; !ok {
		return fmt.Errorf("state2: %s is not journaled", txid)
	}
	return j.append(Entry{Txid: txid, Status: Void, Note: note, VoidAt: at})
}

// MarkOrphan makes txid void because a parent will never be mined.
func (j *Journal) MarkOrphan(txid, note string, at uint32) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.txs[txid]; !ok {
		return fmt.Errorf("state2: %s is not journaled", txid)
	}
	return j.append(Entry{Txid: txid, Status: Void, Note: note, VoidAt: at, Orphan: true})
}

// MarkFinal records that a void entry is dead for good (Entry.Final), its
// note kept. An entry that is not void is refused.
func (j *Journal) MarkFinal(txid string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.txs[txid]
	if !ok {
		return fmt.Errorf("state2: %s is not journaled", txid)
	}
	if e.Status != Void {
		return fmt.Errorf("state2: %s is %s, not void", txid, e.Status)
	}
	return j.append(Entry{Txid: txid, Status: Void, Final: true})
}

// Unconfirmed is every mineable entry (a tree, a token, a halt, a return) not yet known
// mined, void ones included until their void is final or VoidAge blocks
// old at tip: what a confirmation pass asks the chain about. A tip of 0
// keeps every void that is not final.
func (j *Journal) Unconfirmed(tip uint32) []Entry {
	return j.List(func(e Entry) bool {
		if e.Kind != KindTree && e.Kind != KindToken && e.Kind != KindHalt && e.Kind != KindReturn {
			return false
		}
		if e.Status == Void {
			if e.Final {
				return false
			}
			return tip == 0 || e.VoidAt == 0 || tip < e.VoidAt+VoidAge
		}
		return e.Status == Broadcast || e.Status == Sent
	})
}

// ReserveID is the journal key of a reserved tree output.
func ReserveID(tree string, vout uint32) string { return fmt.Sprintf("reserve/%s/%d", tree, vout) }

// Reserve sets output vout of tree aside for issuer's next carrier, unless
// a carrier or another reservation already holds it.
func (j *Journal) Reserve(issuer, tree string, vout uint32) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	id := ReserveID(tree, vout)
	if e, ok := j.txs[id]; ok && e.Status != Void {
		return fmt.Errorf("state2: %s:%d is already reserved", tree, vout)
	}
	for _, e := range j.txs {
		if e.Kind == KindCarrier && e.Tree == tree && e.Vout != nil && *e.Vout == vout {
			return fmt.Errorf("state2: %s:%d is already spent by a carrier", tree, vout)
		}
	}
	v := vout
	return j.append(Entry{Kind: KindReserve, Issuer: issuer, Tree: tree, Vout: &v, Txid: id, Status: Built})
}

// Reserved reports a reservation of tree:vout that is not released and
// that no carrier has taken: the carrier's own entry consumes it.
func (j *Journal) Reserved(tree string, vout uint32) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.txs[ReserveID(tree, vout)]
	if !ok || e.Status != Built {
		return false
	}
	for _, c := range j.txs {
		if c.Kind == KindCarrier && c.Tree == tree && c.Vout != nil && *c.Vout == vout {
			return false
		}
	}
	return true
}

// Release gives a reserved output back, unless a carrier has taken it.
func (j *Journal) Release(tree string, vout uint32, note string) error {
	if !j.Reserved(tree, vout) {
		return fmt.Errorf("state2: %s:%d is not reserved, or a carrier took it", tree, vout)
	}
	return j.MarkNote(ReserveID(tree, vout), Void, 0, note)
}

// Get is the journaled entry and its transaction.
func (j *Journal) Get(txid string) (Entry, *transaction.Transaction, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.txs[txid]
	if !ok {
		return Entry{}, nil, false
	}
	if e.Hex == "" { // a reservation holds no transaction
		return *e, nil, true
	}
	tx, err := transaction.NewTransactionFromHex(e.Hex)
	if err != nil {
		return *e, nil, false
	}
	return *e, tx, true
}

// List is the entries matching keep, in journal order.
func (j *Journal) List(keep func(Entry) bool) []Entry {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []Entry
	for _, id := range j.order {
		if e := j.txs[id]; keep == nil || keep(*e) {
			out = append(out, *e)
		}
	}
	return out
}

// Unsent is every transaction built and not known sent, and every mined
// token its hall's hosts have not taken, in journal order: what to send
// again after a crash.
func (j *Journal) Unsent() []Entry {
	return j.List(func(e Entry) bool {
		if e.Kind == KindReserve {
			return false
		}
		return e.Status == Built || e.Status == Broadcast || (e.Status == Mined && e.Hall != "" && !e.Hosted)
	})
}

// Spine is a chain's tokens in record sequence order (journal order
// among equals: a rebuilt token is journaled after what follows its
// first build), void ones left out.
func (j *Journal) Spine(hall, origin string) []Entry {
	out := j.List(func(e Entry) bool {
		return e.Kind == KindToken && e.Hall == hall && e.Origin == origin && e.Status != Void
	})
	sort.SliceStable(out, func(a, b int) bool { return out[a].Seq < out[b].Seq })
	return out
}

// UsedVouts is the outputs of tree that carriers spend or reservations
// hold.
func (j *Journal) UsedVouts(tree string) []uint32 {
	var out []uint32
	for _, e := range j.List(func(e Entry) bool {
		return (e.Kind == KindCarrier || e.Kind == KindReserve) && e.Tree == tree && e.Vout != nil && e.Status != Void
	}) {
		out = append(out, *e.Vout)
	}
	sort.Slice(out, func(a, b int) bool { return out[a] < out[b] })
	return out
}

// Trees is issuer's funding trees, in journal order.
func (j *Journal) Trees(issuer string) []Entry {
	return j.List(func(e Entry) bool { return e.Kind == KindTree && e.Issuer == issuer && e.Status != Void })
}
