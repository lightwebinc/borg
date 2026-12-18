package reader

import (
	"sync"

	"github.com/lightwebinc/borg/borgrec"
)

// Held is the walk a reader last accepted for an organization.
type Held struct {
	Spine [][32]byte
	Steps [][32]byte
	Tip   [32]byte
}

// Memory keeps what a reader has seen, so that no host can take it back
// (spec 7.3 "Descent"; spec 11.3, "No going back"): the walk last held,
// whose root tokens a later walk must keep; the highest gseq and epoch per
// group; and the recovery anchors' final answers. A service that restarts
// keeps them on disk: an implementation that persists must store what it
// is handed before it returns, never lower a group's gseq or epoch, and
// never change a final answer.
type Memory interface {
	// Held is the walk last accepted for [hall, origin].
	Held(hall string, origin [borgrec.OriginLen]byte) (Held, bool)
	// Hold records a walk the reader accepted. It never replaces a walk
	// that extends the one given (Extends): reads that finish out of
	// order must not put back a shorter walk.
	Hold(hall string, origin [borgrec.OriginLen]byte, h Held) error
	// Seen is the highest gseq and epoch seen of a group.
	Seen(hall string, origin [borgrec.OriginLen]byte, group [borgrec.GroupIDLen]byte) (gseq, epoch uint64, ok bool)
	// See records a group's gseq and epoch; each is kept at the higher of
	// what is held and what is given.
	See(hall string, origin [borgrec.OriginLen]byte, group [borgrec.GroupIDLen]byte, gseq, epoch uint64) error
	// Final is a recovery anchor's final answer (spec section 8): spent by
	// the transaction by, or unspent for good.
	Final(o [borgrec.OriginLen]byte) (by [32]byte, spent, ok bool)
	// SetFinal records one. A final answer is never changed.
	SetFinal(o [borgrec.OriginLen]byte, by [32]byte, spent bool) error
}

type orgKey struct {
	hall   string
	origin [borgrec.OriginLen]byte
}

type groupKey struct {
	org   orgKey
	group [borgrec.GroupIDLen]byte
}

type seen struct{ gseq, epoch uint64 }

// MemMemory is a Memory for the life of the process.
type MemMemory struct {
	mu     sync.Mutex
	held   map[orgKey]Held
	groups map[groupKey]seen
	final  map[[borgrec.OriginLen]byte]finalAnswer
}

// NewMemMemory is an empty MemMemory.
func NewMemMemory() *MemMemory {
	return &MemMemory{held: map[orgKey]Held{}, groups: map[groupKey]seen{}, final: map[[borgrec.OriginLen]byte]finalAnswer{}}
}

// Held implements Memory.
func (m *MemMemory) Held(hall string, origin [borgrec.OriginLen]byte) (Held, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.held[orgKey{hall, origin}]
	return h, ok
}

// Hold implements Memory.
func (m *MemMemory) Hold(hall string, origin [borgrec.OriginLen]byte, h Held) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.held[orgKey{hall, origin}]; ok && Extends(h, old) {
		return nil
	}
	m.held[orgKey{hall, origin}] = Held{
		Spine: append([][32]byte(nil), h.Spine...),
		Steps: append([][32]byte(nil), h.Steps...),
		Tip:   h.Tip,
	}
	return nil
}

// Seen implements Memory.
func (m *MemMemory) Seen(hall string, origin [borgrec.OriginLen]byte, group [borgrec.GroupIDLen]byte) (uint64, uint64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.groups[groupKey{orgKey{hall, origin}, group}]
	return s.gseq, s.epoch, ok
}

// See implements Memory.
func (m *MemMemory) See(hall string, origin [borgrec.OriginLen]byte, group [borgrec.GroupIDLen]byte, gseq, epoch uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := groupKey{orgKey{hall, origin}, group}
	s := m.groups[k]
	m.groups[k] = seen{gseq: max(s.gseq, gseq), epoch: max(s.epoch, epoch)}
	return nil
}

// Final implements Memory.
func (m *MemMemory) Final(o [borgrec.OriginLen]byte) ([32]byte, bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.final[o]
	return f.by, f.spent, ok
}

// SetFinal implements Memory.
func (m *MemMemory) SetFinal(o [borgrec.OriginLen]byte, by [32]byte, spent bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.final[o]; !ok {
		m.final[o] = finalAnswer{by: by, spent: spent}
	}
	return nil
}
