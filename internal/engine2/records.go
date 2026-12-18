package engine2

import (
	"bytes"
	"errors"
	"fmt"
	"sort"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
)

// Signers is keys as signers, each with perms, ascending by key (the
// record's order).
func Signers(perms []string, keys ...[]byte) []borgrec.Signer {
	out := make([]borgrec.Signer, len(keys))
	for i, k := range keys {
		out[i] = borgrec.Signer{Key: append([]byte(nil), k...), Permissions: append([]string(nil), perms...)}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].Key, out[j].Key) < 0 })
	return out
}

// Position is the 1-based position of key among signers (a value of
// `by`), or 0 when it is not one.
func Position(signers []borgrec.Signer, key []byte) uint64 {
	for i, s := range signers {
		if bytes.Equal(s.Key, key) {
			return uint64(i + 1)
		}
	}
	return 0
}

// Empty is the four empty set fields.
func Empty() [4]borgrec.SetField {
	var out [4]borgrec.SetField
	for k := range out {
		out[k].Root = borgrec.EmptyRoot()
	}
	return out
}

// Lists is what a token adds to and removes from each set.
type Lists struct {
	Add, Remove [4][]borgrec.Entry
}

// Put adds e to the set its qualifier names (k).
func (l *Lists) Put(k borgrec.SetKind, e borgrec.Entry) { l.Add[k] = append(l.Add[k], e) }

// Drop removes e from set k.
func (l *Lists) Drop(k borgrec.SetKind, e borgrec.Entry) { l.Remove[k] = append(l.Remove[k], e) }

// ErrLists is a list the contract would refuse: an entry of the wrong
// form for its set, one removed that the state does not hold, one added
// that it does, or one both added and removed.
var ErrLists = errors.New("engine2: lists the contract refuses")

// Apply writes the lists into o against the state before (the state of
// o's base), and returns the state after o. It refuses lists a reader
// would halt on (ErrLists, or the set's bound) and leaves o unchanged
// then. Whether the signers may make the change is the builder's check.
func (l Lists) Apply(o *borgrec.Org, before [4]borgrec.State) ([4]borgrec.State, error) {
	var after [4]borgrec.State
	var fields [4]borgrec.SetField
	for k := range o.Sets {
		kind := borgrec.SetKind(k)
		st := before[k].Clone()
		if st == nil {
			st = borgrec.State{}
		}
		removed := map[[32]byte]bool{}
		for _, e := range l.Remove[k] {
			if _, ok := st[e.Commitment]; !ok {
				return after, fmt.Errorf("%w: %s removes an entry it does not hold", ErrLists, kind)
			}
			removed[e.Commitment] = true
			delete(st, e.Commitment)
		}
		for _, e := range l.Add[k] {
			if err := borgrec.CheckQualifier(kind, e.Qualifier); err != nil {
				return after, fmt.Errorf("%w: %s: %v", ErrLists, kind, err)
			}
			if _, ok := st[e.Commitment]; ok || removed[e.Commitment] {
				return after, fmt.Errorf("%w: %s adds an entry it holds or removes", ErrLists, kind)
			}
			st[e.Commitment] = append([]byte(nil), e.Qualifier...)
		}
		f := borgrec.SetField{Count: uint64(len(st)), Root: st.Root(), Add: sorted(l.Add[k]), Remove: sorted(l.Remove[k])}
		if err := f.Validate(kind); err != nil {
			return after, fmt.Errorf("%w: %v", ErrLists, err)
		}
		fields[k], after[k] = f, st
	}
	o.Sets = fields
	return after, nil
}

func sorted(a []borgrec.Entry) []borgrec.Entry {
	out := append([]borgrec.Entry(nil), a...)
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].Commitment[:], out[j].Commitment[:]) < 0 })
	return out
}

// FirstRecord is a seq 0 record under root, spending origin.
type FirstRecord struct {
	Hall     string
	Name     string
	Root     []byte
	Recovery []byte
	Signers  []borgrec.Signer
	Quorum   uint64
	Opaque   bool
	Created  uint64
	Origin   [borgrec.OriginLen]byte
}

// Org is the record.
func (f FirstRecord) Org() *borgrec.Org {
	return &borgrec.Org{
		Hall: f.Hall, Org: f.Root, Name: f.Name, Created: f.Created, Opaque: f.Opaque,
		Signers: f.Signers, Quorum: f.Quorum, By: []uint64{borgrec.ByRoot}, Recovery: f.Recovery,
		Sets: Empty(), Origin: f.Origin,
	}
}

func clone(o *borgrec.Org) *borgrec.Org {
	c := *o
	c.Signers = make([]borgrec.Signer, len(o.Signers))
	for i, s := range o.Signers {
		c.Signers[i] = borgrec.Signer{Key: s.Key, Permissions: append([]string(nil), s.Permissions...)}
	}
	c.By = nil
	c.Extra = nil
	for k := range c.Sets {
		c.Sets[k].Add, c.Sets[k].Remove = nil, nil
	}
	return &c
}

// NextStep is the record of a step on parentTx signed by the signers at
// the 1-based positions by, changing nothing yet: the caller edits it and
// applies its lists (Lists.Apply) against the parent's state.
func NextStep(parentTx *transaction.Transaction, parent *borgrec.Org, by ...uint64) *borgrec.Org {
	o := clone(parent)
	o.Seq, o.Prev, o.Base = parent.Seq+1, borgrec.Txid(parentTx), borgrec.Txid(parentTx)
	o.By = append([]uint64(nil), by...)
	sort.Slice(o.By, func(i, j int) bool { return o.By[i] < o.By[j] })
	return o
}

// NextRoot is the record of a root token on parentTx whose lists apply to
// the state after base (a resume names the last token it keeps), signed
// by `by` (ByRoot, or ByRecovery for a recovery token).
func NextRoot(parentTx *transaction.Transaction, parent *borgrec.Org, base [32]byte, by uint64) *borgrec.Org {
	o := clone(parent)
	o.Seq, o.Prev, o.Base = parent.Seq+1, borgrec.Txid(parentTx), base
	o.By = []uint64{by}
	return o
}

// CloseRecord is the root token that closes a chain: no signers, quorum 0
// and every set empty after it.
func CloseRecord(parentTx *transaction.Transaction, parent *borgrec.Org, state [4]borgrec.State) (*borgrec.Org, error) {
	o := NextRoot(parentTx, parent, borgrec.Txid(parentTx), borgrec.ByRoot)
	o.Signers, o.Quorum = nil, 0
	var l Lists
	for k := range state {
		for _, e := range state[k].Entries() {
			l.Drop(borgrec.SetKind(k), e)
		}
	}
	if _, err := l.Apply(o, state); err != nil {
		return nil, err
	}
	return o, nil
}
