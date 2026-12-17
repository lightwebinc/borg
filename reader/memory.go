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
// (spec 7.3 "Descent"; spec 11.3, "No going back"). An implementation that
// persists must store what it is handed before it returns, and never lower
// a group's gseq or epoch on its own.
type Memory interface {
	// Held is the walk last accepted for [hall, origin].
	Held(hall string, origin [borgrec.OriginLen]byte) (Held, bool)
	// Hold records a walk the reader accepted.
	Hold(hall string, origin [borgrec.OriginLen]byte, h Held) error
	// Seen is the highest gseq and epoch seen of a group.
	Seen(hall string, origin [borgrec.OriginLen]byte, group [borgrec.GroupIDLen]byte) (gseq, epoch uint64, ok bool)
	// See records a group's gseq and epoch; each is kept at the higher of
	// what is held and what is given.
	See(hall string, origin [borgrec.OriginLen]byte, group [borgrec.GroupIDLen]byte, gseq, epoch uint64) error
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
}

// NewMemMemory is an empty MemMemory.
func NewMemMemory() *MemMemory {
	return &MemMemory{held: map[orgKey]Held{}, groups: map[groupKey]seen{}}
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
