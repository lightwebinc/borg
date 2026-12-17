package borgrec

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"sort"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/commit"
	"github.com/lightwebinc/bcommon/record"
)

// Group record keys, after the head.
const (
	GKGroup        = 4
	GKSeq          = 5
	GKPrev         = 6
	GKName         = 7
	GKEpoch        = 8
	GKEpochSeq     = 9
	GKCommitment   = 10
	GKAdd          = 11
	GKRemove       = 12
	GKCount        = 13
	GKMembers      = 14
	GKRotateOnJoin = 15
	GKRotateEvery  = 16
	GKWraps        = 17
	GKCreated      = 18
	GKReceive      = 19
	gkLast         = GKReceive
)

// Group is one group record: one change of a group's membership, on a
// carrier the organization's token commits under the group's identifier. A
// record that begins an epoch is that epoch's descriptor.
type Group struct {
	Head                          // keys 1 to 3
	Group        [GroupIDLen]byte // key 4, random at creation
	Seq          uint64           // key 5, gseq: 0 for the first record, then one more
	Prev         [32]byte         // key 6, the commitment of the record at gseq-1; zero at 0
	Name         string           // key 7
	Epoch        uint64           // key 8
	EpochSeq     uint64           // key 9, the gseq of the record that began this epoch
	Commitment   [32]byte         // key 10, the commitment to this epoch's key
	Add          [][]byte         // key 11, members added, ascending
	Remove       [][]byte         // key 12, members removed, ascending
	Count        uint64           // key 13, members after this record
	Members      [32]byte         // key 14, MembersRoot after this record
	RotateOnJoin bool             // key 15, adding a member also begins an epoch
	RotateEvery  uint64           // key 16, blocks; 0 means no schedule
	Wraps        [][32]byte       // key 17, the wrap carriers that release this record's epoch key
	Created      uint64           // key 18, Unix seconds, a claim
	Receive      []byte           // key 19, the epoch's receiving key (ReceivingKey)
	Extra        cbor.Map         // integer keys above 19, preserved and ignored
}

// BeginsEpoch reports whether this record began its epoch.
func (g *Group) BeginsEpoch() bool { return g.EpochSeq == g.Seq }

// EpochID is the identifier of the record's epoch.
func (g *Group) EpochID() [32]byte {
	return EpochID(g.Hall, g.Origin, g.Group, uint32(g.Epoch), g.Commitment)
}

// MembersRoot is the RFC 6962 root a group record commits its members to:
// the leaves are SHA-256 of each 33-byte identity key, in ascending order of
// the keys' bytes. The empty set's root is SHA-256 of nothing.
func MembersRoot(keys [][]byte) [32]byte {
	sorted := make([][]byte, len(keys))
	copy(sorted, keys)
	sort.Slice(sorted, func(i, j int) bool { return bytes.Compare(sorted[i], sorted[j]) < 0 })
	leaves := make([][32]byte, len(sorted))
	for i, k := range sorted {
		leaves[i] = sha256.Sum256(k)
	}
	return commit.Root(leaves)
}

// Validate applies every rule that needs only the record itself.
func (g *Group) Validate() error {
	if err := record.CheckExtra(g.Extra, gkLast, gkLast+1); err != nil {
		return err
	}
	if err := g.check(); err != nil {
		return err
	}
	if err := record.InRange(g.Seq, 0, MaxSafe, "gseq"); err != nil {
		return err
	}
	if err := checkName(g.Name); err != nil {
		return err
	}
	if err := record.InRange(g.Epoch, 0, MaxEpoch, "epoch"); err != nil {
		return err
	}
	if err := record.InRange(g.EpochSeq, 0, MaxSafe, "epochSeq"); err != nil {
		return err
	}
	for _, l := range [][][]byte{g.Add, g.Remove} {
		if len(l) > MaxDelta {
			return ErrList
		}
		for _, k := range l {
			if err := CheckIdentity(k); err != nil {
				return err
			}
		}
		if err := sortedDistinctKeys(l); err != nil {
			return err
		}
	}
	if err := record.InRange(g.Count, 0, MaxMembers, "count"); err != nil {
		return err
	}
	if err := record.InRange(g.RotateEvery, 0, MaxEpoch, "rotateEvery"); err != nil {
		return err
	}
	if len(g.Wraps) > MaxWraps {
		return fmt.Errorf("%w: wraps", ErrList)
	}
	if err := record.Ascending32(g.Wraps); err != nil {
		return err
	}
	if err := record.InRange(g.Created, 1, MaxTime, "created"); err != nil {
		return err
	}
	if err := checkOrgKey(g.Receive); err != nil {
		return fmt.Errorf("%w: receive", err)
	}
	return g.cross()
}

// cross is the rules across fields.
func (g *Group) cross() error {
	for _, a := range g.Add {
		for _, r := range g.Remove {
			if bytes.Equal(a, r) {
				return fmt.Errorf("%w: a member both added and removed", ErrList)
			}
		}
		if IsAnyone(a) {
			return ErrMembers
		}
	}
	if (g.Seq == 0) != zero32(g.Prev[:]) {
		return fmt.Errorf("%w: prev is zero exactly at gseq 0", ErrChain)
	}
	if g.EpochSeq > g.Seq {
		return fmt.Errorf("%w: epochSeq after gseq", ErrChain)
	}
	if g.Seq == 0 && (g.Epoch != 0 || g.EpochSeq != 0) {
		return fmt.Errorf("%w: the first record begins epoch 0", ErrChain)
	}
	if g.Seq == 0 && (len(g.Remove) != 0 || g.Count != uint64(len(g.Add))) {
		return fmt.Errorf("%w: the first record adds its whole membership", ErrCount)
	}
	return nil
}

// Encode writes the group record in canonical CBOR.
func (g *Group) Encode() ([]byte, error) {
	if err := g.Validate(); err != nil {
		return nil, err
	}
	m := append(g.pairs(MagicGroup),
		cbor.Pair{Key: uint64(GKGroup), Val: append([]byte(nil), g.Group[:]...)},
		cbor.Pair{Key: uint64(GKSeq), Val: g.Seq},
		cbor.Pair{Key: uint64(GKPrev), Val: append([]byte(nil), g.Prev[:]...)},
		cbor.Pair{Key: uint64(GKName), Val: g.Name},
		cbor.Pair{Key: uint64(GKEpoch), Val: g.Epoch},
		cbor.Pair{Key: uint64(GKEpochSeq), Val: g.EpochSeq},
		cbor.Pair{Key: uint64(GKCommitment), Val: append([]byte(nil), g.Commitment[:]...)},
		cbor.Pair{Key: uint64(GKAdd), Val: valuesBytes(g.Add)},
		cbor.Pair{Key: uint64(GKRemove), Val: valuesBytes(g.Remove)},
		cbor.Pair{Key: uint64(GKCount), Val: g.Count},
		cbor.Pair{Key: uint64(GKMembers), Val: append([]byte(nil), g.Members[:]...)},
		cbor.Pair{Key: uint64(GKRotateOnJoin), Val: g.RotateOnJoin},
		cbor.Pair{Key: uint64(GKRotateEvery), Val: g.RotateEvery},
		cbor.Pair{Key: uint64(GKWraps), Val: record.Values32(g.Wraps)},
		cbor.Pair{Key: uint64(GKCreated), Val: g.Created},
		cbor.Pair{Key: uint64(GKReceive), Val: append([]byte(nil), g.Receive...)},
	)
	return record.Encode(m, g.Extra, MaxCarrierRecord)
}

// DecodeGroup parses a group record in the refusal order.
func DecodeGroup(p []byte) (*Group, error) {
	f, err := decodeRecord(p, MaxCarrierRecord, gkLast, MagicGroup)
	if err != nil {
		return nil, err
	}
	g := &Group{Extra: f.Extra}
	if g.Head, err = f.head(); err != nil {
		return nil, err
	}
	b, err := f.BytesN(GKGroup, GroupIDLen)
	if err != nil {
		return nil, err
	}
	copy(g.Group[:], b)
	if g.Seq, err = f.Uint(GKSeq, 0, MaxSafe); err != nil {
		return nil, err
	}
	if b, err = f.BytesN(GKPrev, 32); err != nil {
		return nil, err
	}
	copy(g.Prev[:], b)
	if g.Name, err = f.Text(GKName); err != nil {
		return nil, err
	}
	if err := checkName(g.Name); err != nil {
		return nil, err
	}
	if g.Epoch, err = f.Uint(GKEpoch, 0, MaxEpoch); err != nil {
		return nil, err
	}
	if g.EpochSeq, err = f.Uint(GKEpochSeq, 0, MaxSafe); err != nil {
		return nil, err
	}
	if b, err = f.BytesN(GKCommitment, 32); err != nil {
		return nil, err
	}
	copy(g.Commitment[:], b)
	if g.Add, err = f.listKeys(GKAdd, MaxDelta); err != nil {
		return nil, err
	}
	if g.Remove, err = f.listKeys(GKRemove, MaxDelta); err != nil {
		return nil, err
	}
	if g.Count, err = f.Uint(GKCount, 0, MaxMembers); err != nil {
		return nil, err
	}
	if b, err = f.BytesN(GKMembers, 32); err != nil {
		return nil, err
	}
	copy(g.Members[:], b)
	if g.RotateOnJoin, err = f.Bool(GKRotateOnJoin); err != nil {
		return nil, err
	}
	if g.RotateEvery, err = f.Uint(GKRotateEvery, 0, MaxEpoch); err != nil {
		return nil, err
	}
	if g.Wraps, err = f.List32(GKWraps, MaxWraps); err != nil {
		return nil, err
	}
	if err := record.Ascending32(g.Wraps); err != nil {
		return nil, err
	}
	if g.Created, err = f.Uint(GKCreated, 1, MaxTime); err != nil {
		return nil, err
	}
	if g.Receive, err = f.BytesN(GKReceive, 33); err != nil {
		return nil, err
	}
	if err := checkOrgKey(g.Receive); err != nil {
		return nil, fmt.Errorf("%w: receive", err)
	}
	if err := g.cross(); err != nil {
		return nil, err
	}
	return g, nil
}

// CheckGroupTransition is the rule a group record at gseq above 0 meets
// against its predecessor, whose carrier's commitment is prevCommitment. A
// host applies it from bytes when it admits the carrier, which is submitted
// with its predecessor's. It is what makes removal a rekey: a record that
// removes anyone, or adds anyone while the predecessor asks for rotation on
// join, begins the next epoch with a different commitment, and no other
// record may change the epoch's key. The issuer may differ: any holder of
// the group's permission writes the next record.
func CheckGroupTransition(prev *Group, prevCommitment [32]byte, next *Group) error {
	if next.Seq == 0 {
		return fmt.Errorf("%w: gseq 0 has no predecessor", ErrStep)
	}
	if !next.Of(prev.Hall, prev.Origin) || next.Group != prev.Group ||
		next.Seq != prev.Seq+1 || next.Prev != prevCommitment {
		return fmt.Errorf("%w: not the successor of the record given", ErrStep)
	}
	mustRotate := len(next.Remove) > 0 || (prev.RotateOnJoin && len(next.Add) > 0)
	switch {
	case next.Epoch == prev.Epoch:
		if mustRotate {
			return ErrRotation
		}
		if next.Commitment != prev.Commitment || next.EpochSeq != prev.EpochSeq || !bytes.Equal(next.Receive, prev.Receive) {
			return fmt.Errorf("%w: the epoch's key changed without a new epoch", ErrRotation)
		}
	case next.Epoch > prev.Epoch:
		// An epoch may rise by more than one: a step that removes a
		// rotation adds a record above every epoch it removes.
		if next.Commitment == prev.Commitment || bytes.Equal(next.Receive, prev.Receive) {
			return fmt.Errorf("%w: a new epoch reuses the key", ErrRotation)
		}
		if next.EpochSeq != next.Seq {
			return fmt.Errorf("%w: a new epoch begins at this gseq", ErrRotation)
		}
	default:
		return fmt.Errorf("%w: epoch falls", ErrStep)
	}
	if prev.Count+uint64(len(next.Add)) < uint64(len(next.Remove)) ||
		prev.Count+uint64(len(next.Add))-uint64(len(next.Remove)) != next.Count {
		return ErrCount
	}
	return nil
}

// GroupRecord is a group record with its carrier's commitment.
type GroupRecord struct {
	Commitment [32]byte
	Record     *Group
}

// GroupState is a group read from its line.
type GroupState struct {
	// Line is the records from gseq 0, in order.
	Line []GroupRecord
	// Members are the group's members, ascending.
	Members [][]byte
	// Tip is the last record: its epoch and commitment are current.
	Tip *Group
}

// Holds reports whether key is a member.
func (s *GroupState) Holds(key []byte) bool {
	i := sort.Search(len(s.Members), func(i int) bool { return bytes.Compare(s.Members[i], key) >= 0 })
	return i < len(s.Members) && bytes.Equal(s.Members[i], key)
}

// Names reports whether a record of the line names the wrap carrier at
// commitment for the epoch given, under the issuer given: what makes a wrap
// current.
func (s *GroupState) Names(commitment [32]byte, epoch uint64, issuer []byte) bool {
	for _, r := range s.Line {
		if r.Record.Epoch != epoch || !bytes.Equal(r.Record.Issuer, issuer) {
			continue
		}
		for _, w := range r.Record.Wraps {
			if w == commitment {
				return true
			}
		}
	}
	return false
}

// ReadGroup reads one group of the organization [hall, origin] from the
// current entries of the groups set and the records a reader holds, by
// commitment. Every entry under the group's identifier needs its record: a
// host that withholds one would otherwise leave a shorter line that reads
// well, with a removed member back and an old epoch current. A record no
// entry names is not current and is ignored. The records must form
// exactly one line from gseq 0 by prev, each the successor of the one
// before (CheckGroupTransition), and each member list must fold to the
// count and root its record declares. If they do not (two records at one
// gseq, a gap, a record whose prev is not the record before it, a record of
// another group or organization), the whole group fails closed: the error is
// ErrLine, the group has no members and keys nothing.
func ReadGroup(hall string, origin [OriginLen]byte, group [GroupIDLen]byte, entries []Entry, records []GroupRecord) (*GroupState, error) {
	have := map[[32]byte]*Group{}
	for _, r := range records {
		have[r.Commitment] = r.Record
	}
	var line []GroupRecord
	for _, e := range entries {
		eg, epoch, ok := GroupEntry(e.Qualifier)
		if !ok || eg != group {
			continue
		}
		g := have[e.Commitment]
		if g == nil {
			return nil, fmt.Errorf("%w: an entry of the group whose record is not held", ErrLine)
		}
		if g.Epoch != uint64(epoch) {
			return nil, fmt.Errorf("%w: an entry's epoch is not its record's", ErrLine)
		}
		line = append(line, GroupRecord{Commitment: e.Commitment, Record: g})
	}
	if len(line) == 0 {
		return nil, fmt.Errorf("%w: no record", ErrLine)
	}
	sort.SliceStable(line, func(i, j int) bool { return line[i].Record.Seq < line[j].Record.Seq })
	set := map[string]bool{}
	for i, r := range line {
		g := r.Record
		if !g.Of(hall, origin) || g.Group != group {
			return nil, fmt.Errorf("%w: a record of another group or organization", ErrLine)
		}
		if g.Seq != uint64(i) {
			return nil, fmt.Errorf("%w: no single record at gseq %d", ErrLine, i)
		}
		if i > 0 {
			if err := CheckGroupTransition(line[i-1].Record, line[i-1].Commitment, g); err != nil {
				return nil, fmt.Errorf("%w: gseq %d: %v", ErrLine, i, err)
			}
		}
		for _, k := range g.Remove {
			if !set[string(k)] {
				return nil, fmt.Errorf("%w: gseq %d removes a key that is not a member", ErrLine, i)
			}
			delete(set, string(k))
		}
		for _, k := range g.Add {
			if set[string(k)] {
				return nil, fmt.Errorf("%w: gseq %d adds a member", ErrLine, i)
			}
			set[string(k)] = true
		}
		keys := make([][]byte, 0, len(set))
		for k := range set {
			keys = append(keys, []byte(k))
		}
		if uint64(len(keys)) != g.Count || MembersRoot(keys) != g.Members {
			return nil, fmt.Errorf("%w: gseq %d does not fold to its count and members root", ErrLine, i)
		}
	}
	st := &GroupState{Line: line, Tip: line[len(line)-1].Record}
	for k := range set {
		st.Members = append(st.Members, []byte(k))
	}
	sort.Slice(st.Members, func(i, j int) bool { return bytes.Compare(st.Members[i], st.Members[j]) < 0 })
	return st, nil
}

// ReceiveInfo is the HKDF info string of a group's receiving key.
const ReceiveInfo = "borg group receiving v2"

// ReceivingKey is the private half of an epoch's receiving key, which only
// holders of the epoch key derive: HKDF-SHA-256 with the epoch key as input
// key material, salt hall || origin || group || epoch (4 bytes big endian),
// info ReceiveInfo, 32 bytes read as a big-endian integer mod the curve
// order. In the negligible case of zero the info takes one more byte, 1,
// then 2, and so on. Anyone may seal to the public half the epoch's group
// record carries.
func ReceivingKey(epochKey [32]byte, hall string, origin [OriginLen]byte, group [GroupIDLen]byte, epoch uint32) (*ec.PrivateKey, error) {
	salt := make([]byte, 0, len(hall)+OriginLen+GroupIDLen+4)
	salt = append(append(append(append(salt, hall...), origin[:]...), group[:]...), byte(epoch>>24), byte(epoch>>16), byte(epoch>>8), byte(epoch))
	n := ec.S256().N
	for c := 0; c < 256; c++ {
		info := ReceiveInfo
		if c > 0 {
			info += string([]byte{byte(c)})
		}
		k, err := hkdf.Key(sha256.New, epochKey[:], salt, info, 32)
		if err != nil {
			return nil, err
		}
		d := new(big.Int).Mod(new(big.Int).SetBytes(k), n)
		if d.Sign() != 0 {
			priv, _ := ec.PrivateKeyFromBytes(d.FillBytes(make([]byte, 32)))
			return priv, nil
		}
	}
	return nil, errors.New("borgrec: no receiving key")
}
