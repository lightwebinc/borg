package borgrec

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"sort"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/commit"
)

// SetKind names one of the four sets a token commits to.
type SetKind int

// The four sets, in the order of their record keys.
const (
	SetRoll SetKind = iota
	SetPolicy
	SetGroups
	SetIndex
)

func (k SetKind) String() string {
	return [...]string{"roll", "policy", "groups", "index"}[k]
}

// Max is the most entries the set may hold.
func (k SetKind) Max() uint64 {
	if k == SetIndex {
		return MaxIndex
	}
	return MaxSet
}

// Entry is one carrier a set holds: the carrier's txid (hash byte order)
// and the qualifier that says, in the token, what the carrier is.
type Entry struct {
	Commitment [32]byte
	Qualifier  []byte
}

// Leaf is the entry's leaf datum: commitment || qualifier.
func (e Entry) Leaf() []byte {
	return append(append(make([]byte, 0, 32+len(e.Qualifier)), e.Commitment[:]...), e.Qualifier...)
}

// Equal reports the same commitment under the same qualifier.
func (e Entry) Equal(o Entry) bool {
	return e.Commitment == o.Commitment && bytes.Equal(e.Qualifier, o.Qualifier)
}

// Policy kinds, the first byte of a policy entry's qualifier and key 4 of a
// policy record.
const (
	KindDefinition  = 0
	KindBinding     = 1
	KindOrgBinding  = 2
	policyKindCount = 3
)

// RollQualifier is the qualifier of a grant: its issuer.
func RollQualifier(issuer []byte) []byte { return append([]byte(nil), issuer...) }

// PolicyQualifier is the qualifier of a policy record: its kind, then its
// role.
func PolicyQualifier(kind byte, role string) []byte {
	return append([]byte{kind}, role...)
}

// GroupQualifierLen is the length of a group record's qualifier.
const GroupQualifierLen = GroupIDLen + 4

// GroupQualifier is the qualifier of a group record: the group identifier,
// then the record's epoch as 4 bytes big endian. The epoch is there so that
// a host sees, from a step's lists alone, the epochs it removes and adds.
func GroupQualifier(group [GroupIDLen]byte, epoch uint32) []byte {
	return append(append([]byte(nil), group[:]...), byte(epoch>>24), byte(epoch>>16), byte(epoch>>8), byte(epoch))
}

// GroupEntry splits a groups qualifier into group and epoch.
func GroupEntry(q []byte) (group [GroupIDLen]byte, epoch uint32, ok bool) {
	if len(q) != GroupQualifierLen {
		return group, 0, false
	}
	copy(group[:], q)
	return group, uint32(q[16])<<24 | uint32(q[17])<<16 | uint32(q[18])<<8 | uint32(q[19]), true
}

// CheckQualifier holds a qualifier to its set's form: a canonical key for
// the roll; one kind byte and a role name for the policy set; 20 bytes for
// the group records; nothing for the index.
func CheckQualifier(k SetKind, q []byte) error {
	switch k {
	case SetRoll:
		if CheckIdentity(q) != nil {
			return fmt.Errorf("%w: roll", ErrQualifier)
		}
	case SetPolicy:
		if len(q) < 2 || q[0] >= policyKindCount || CheckRoleName(string(q[1:])) != nil {
			return fmt.Errorf("%w: policy", ErrQualifier)
		}
	case SetGroups:
		if len(q) != GroupQualifierLen {
			return fmt.Errorf("%w: groups", ErrQualifier)
		}
	case SetIndex:
		if len(q) != 0 {
			return fmt.Errorf("%w: index", ErrQualifier)
		}
	}
	return nil
}

// PolicyEntry splits a policy entry's qualifier into kind and role. The
// qualifier has passed CheckQualifier.
func PolicyEntry(q []byte) (kind byte, role string) { return q[0], string(q[1:]) }

// SetField is one set as a token writes it: the number of entries after the
// token, the set's root, and the entries entering and leaving.
type SetField struct {
	Count  uint64
	Root   [32]byte
	Add    []Entry
	Remove []Entry
}

// EmptyRoot is the root of the empty set: SHA-256 of nothing.
func EmptyRoot() [32]byte { return sha256.Sum256(nil) }

// SetRoot is the RFC 6962 root (bcommon commit) over the entries in
// ascending order of their commitments, each leaf commitment || qualifier.
func SetRoot(entries []Entry) [32]byte {
	sorted := append([]Entry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool {
		return bytes.Compare(sorted[i].Commitment[:], sorted[j].Commitment[:]) < 0
	})
	leaves := make([][]byte, len(sorted))
	for i, e := range sorted {
		leaves[i] = e.Leaf()
	}
	return commit.RootOfBytes(leaves)
}

func checkEntries(k SetKind, a []Entry, what string) error {
	if len(a) > MaxDelta {
		return fmt.Errorf("%w: %s %s", ErrSet, k, what)
	}
	for i, e := range a {
		if i > 0 && bytes.Compare(a[i-1].Commitment[:], e.Commitment[:]) >= 0 {
			return fmt.Errorf("%w: %s %s is not ascending", ErrSet, k, what)
		}
		if err := CheckQualifier(k, e.Qualifier); err != nil {
			return err
		}
	}
	return nil
}

// Validate holds the field to its bounds: the count, each list of at most
// 64 entries ascending by commitment with qualifiers of the set's form, and
// no commitment in both lists.
func (s *SetField) Validate(k SetKind) error {
	if s.Count > k.Max() {
		return fmt.Errorf("%w: %s count", ErrSet, k)
	}
	if err := checkEntries(k, s.Add, "add"); err != nil {
		return err
	}
	if err := checkEntries(k, s.Remove, "remove"); err != nil {
		return err
	}
	i, j := 0, 0
	for i < len(s.Add) && j < len(s.Remove) {
		switch c := bytes.Compare(s.Add[i].Commitment[:], s.Remove[j].Commitment[:]); {
		case c == 0:
			return fmt.Errorf("%w: %s adds and removes one commitment", ErrSet, k)
		case c < 0:
			i++
		default:
			j++
		}
	}
	return nil
}

func entryValues(a []Entry) []cbor.Value {
	out := make([]cbor.Value, len(a))
	for i, e := range a {
		out[i] = []cbor.Value{append([]byte(nil), e.Commitment[:]...), append([]byte{}, e.Qualifier...)}
	}
	return out
}

func (s *SetField) value() cbor.Value {
	return []cbor.Value{s.Count, append([]byte(nil), s.Root[:]...), entryValues(s.Add), entryValues(s.Remove)}
}

func decodeEntries(v cbor.Value, k SetKind) ([]Entry, error) {
	a, ok := v.([]cbor.Value)
	if !ok || len(a) > MaxDelta {
		return nil, fmt.Errorf("%w: %s", ErrSet, k)
	}
	out := make([]Entry, len(a))
	for i, x := range a {
		p, ok := x.([]cbor.Value)
		if !ok || len(p) != 2 {
			return nil, fmt.Errorf("%w: %s entry", ErrSet, k)
		}
		c, ok1 := p[0].([]byte)
		q, ok2 := p[1].([]byte)
		if !ok1 || !ok2 || len(c) != 32 {
			return nil, fmt.Errorf("%w: %s entry", ErrSet, k)
		}
		copy(out[i].Commitment[:], c)
		out[i].Qualifier = q
	}
	return out, nil
}

func decodeSetField(v cbor.Value, k SetKind) (SetField, error) {
	var s SetField
	a, ok := v.([]cbor.Value)
	if !ok || len(a) != 4 {
		return s, fmt.Errorf("%w: %s", ErrSet, k)
	}
	n, ok1 := a[0].(uint64)
	r, ok2 := a[1].([]byte)
	if !ok1 || !ok2 || len(r) != 32 {
		return s, fmt.Errorf("%w: %s", ErrSet, k)
	}
	s.Count = n
	copy(s.Root[:], r)
	var err error
	if s.Add, err = decodeEntries(a[2], k); err != nil {
		return s, err
	}
	if s.Remove, err = decodeEntries(a[3], k); err != nil {
		return s, err
	}
	return s, s.Validate(k)
}

// State is the entries of one set: commitment to qualifier.
type State map[[32]byte][]byte

// Entries is the state as entries, ascending by commitment.
func (s State) Entries() []Entry {
	out := make([]Entry, 0, len(s))
	for c, q := range s {
		out = append(out, Entry{Commitment: c, Qualifier: q})
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].Commitment[:], out[j].Commitment[:]) < 0 })
	return out
}

// Root is SetRoot of the state.
func (s State) Root() [32]byte { return SetRoot(s.Entries()) }

// Clone is a copy of the state.
func (s State) Clone() State {
	out := make(State, len(s))
	for c, q := range s {
		out[c] = q
	}
	return out
}

// StateOf is the state holding exactly the entries given.
func StateOf(entries []Entry) State {
	out := make(State, len(entries))
	for _, e := range entries {
		out[e.Commitment] = e.Qualifier
	}
	return out
}

// Matches is the one test of a set's state against a token: the entries
// hash to the root and count the token declares.
func (s State) Matches(f *SetField) bool {
	return uint64(len(s)) == f.Count && s.Root() == f.Root
}

// Fold applies a token's lists to the state before it: less remove, plus
// add. ok is false, and the state returned is the state given, when the
// result is not exactly the token's count and root, when an entry to remove
// is absent or is held under another qualifier, or when an entry to add is
// present. Each set is folded alone.
//
// For a step the result is the set's state after it: a step that does not
// fold changes nothing in that set. For a root token the result is how a
// host comes to hold the entries its declared root names: when it does not
// fold, the set is unresolved (Resolve).
func Fold(before State, f *SetField) (after State, ok bool) {
	next := before.Clone()
	for _, e := range f.Remove {
		q, held := next[e.Commitment]
		if !held || !bytes.Equal(q, e.Qualifier) {
			return before, false
		}
		delete(next, e.Commitment)
	}
	for _, e := range f.Add {
		if _, held := next[e.Commitment]; held {
			return before, false
		}
		next[e.Commitment] = e.Qualifier
	}
	if !next.Matches(f) {
		return before, false
	}
	return next, true
}

// Resolve is a root token's set: the fold from the state after its base.
// resolved is false when the fold does not give the root and count the
// token declares; the set is then unresolved, a reader fails closed for it,
// and a later root token whose fold matches mends it.
func Resolve(base State, f *SetField) (state State, resolved bool) {
	next, ok := Fold(base, f)
	if !ok {
		return nil, false
	}
	return next, true
}
