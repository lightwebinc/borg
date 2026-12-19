package reader

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/lightwebinc/borg/borgrec"
)

// Skew is the allowance for the reader's clock on a grant's expiry (spec
// section 10).
const Skew = 300 * time.Second

// Carrier is the carrier the entry e of set k commits, read by commitment
// from the hosts and checked from its bytes: its transaction and funding
// tree (borgrec.CheckCarrierTx), and that its own fields give the entry
// (borgrec.Carrier.Counts). Nil when no host answers one that does: a
// missing carrier only narrows what the reader grants.
func (o *Org) Carrier(ctx context.Context, k borgrec.SetKind, e borgrec.Entry) *borgrec.Carrier {
	c, _ := o.CarrierAnswered(ctx, k, e)
	return c
}

// CarrierAnswered is Carrier, and whether a host answered a carrier that
// verifies: answered with a nil carrier is one that does not count for
// the entry (ineffective); not answered is one nobody has shown, which
// may count.
func (o *Org) CarrierAnswered(ctx context.Context, k borgrec.SetKind, e borgrec.Entry) (*borgrec.Carrier, bool) {
	r := o.r
	r.mu.Lock()
	c, ok := r.carriers[e.Commitment]
	r.mu.Unlock()
	if ok {
		if c.Counts(k, e, o.Hall, o.Origin) {
			return c, true
		}
		return nil, true
	}
	for _, h := range r.Hosts {
		tx, err := h.Carrier(ctx, o.Hall, o.Origin, e.Commitment)
		if err != nil {
			o.Faults = append(o.Faults, err)
			continue
		}
		if tx == nil || len(tx.Inputs) != 1 {
			continue
		}
		c, err := borgrec.CheckCarrierTx(tx, tx.Inputs[0].SourceTransaction)
		if err != nil || c.Commitment != e.Commitment {
			o.Faults = append(o.Faults, fmt.Errorf("reader: a carrier answered for %x does not verify", e.Commitment[:8]))
			continue
		}
		r.mu.Lock()
		r.carriers[e.Commitment] = c
		r.mu.Unlock()
		if c.Counts(k, e, o.Hall, o.Origin) {
			return c, true
		}
		return nil, true
	}
	return nil, false
}

// entries is the current entries of set k after the tip, ascending by
// commitment, or ErrUnresolved.
func (o *Org) entries(k borgrec.SetKind) ([]borgrec.Entry, error) {
	if o.Sets == nil {
		return nil, ErrUnverified
	}
	if !o.Sets.Resolved[k] {
		return nil, fmt.Errorf("%w: %s", ErrUnresolved, k)
	}
	st := o.Sets.State[k]
	out := make([]borgrec.Entry, 0, len(st))
	for c, q := range st {
		out = append(out, borgrec.Entry{Commitment: c, Qualifier: q})
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].Commitment[:], out[j].Commitment[:]) < 0 })
	return out, nil
}

// Member reports whether key is a current member (spec section 10): a
// grant in the roll after the tip, whose carrier verifies under its
// issuer, that grants member and has not expired. A grant with no reveal,
// whose expiry an outside reader cannot see, is current until it leaves the
// roll in an opaque organization, and is never current in a transparent
// one. An unresolved roll is an error: no one is a member.
func (o *Org) Member(ctx context.Context, key []byte) (bool, error) {
	es, err := o.entries(borgrec.SetRoll)
	if err != nil {
		return false, err
	}
	now := o.r.now()
	for _, e := range es {
		c := o.Carrier(ctx, borgrec.SetRoll, e)
		if c == nil || c.Grant == nil || !bytes.Equal(c.Grant.Subject, key) {
			continue
		}
		if grantCurrent(c.Grant, now, o.Walk.TipOrg.Opaque) {
			return true, nil
		}
	}
	return false, nil
}

// grantCurrent applies spec section 10 to one grant of the roll. Without a
// reveal a grant is current only in an opaque organization, until it
// leaves the roll; in a transparent one it counts for nothing.
func grantCurrent(g *borgrec.Grant, now time.Time, opaque bool) bool {
	vals, err := g.CheckReveal()
	if err != nil {
		return false
	}
	if vals == nil {
		return opaque
	}
	toks, err := borgrec.ParseScope(vals["scope"])
	if err != nil || !borgrec.Grants(toks, borgrec.VerbMember) {
		return false
	}
	exp, err := borgrec.ParseExpiry(vals["expiry"])
	return err == nil && now.Before(exp.Add(Skew))
}

// GroupIDs are the groups the groups set holds entries of after the tip.
func (o *Org) GroupIDs() ([][borgrec.GroupIDLen]byte, error) {
	es, err := o.entries(borgrec.SetGroups)
	if err != nil {
		return nil, err
	}
	seen := map[[borgrec.GroupIDLen]byte]bool{}
	var out [][borgrec.GroupIDLen]byte
	for _, e := range es {
		if g, _, ok := borgrec.GroupEntry(e.Qualifier); ok && !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out, nil
}

// Group reads one group from the entries after the tip and the records the
// hosts answer (borgrec.ReadGroup): one line from gseq 0, or the whole
// group fails closed. A group whose tip is below the highest gseq or epoch
// this reader has seen of it is ErrBehind and keys nothing here (spec
// 11.3); otherwise what was read is remembered.
func (o *Org) Group(ctx context.Context, id [borgrec.GroupIDLen]byte) (*borgrec.GroupState, error) {
	es, err := o.entries(borgrec.SetGroups)
	if err != nil {
		return nil, err
	}
	var mine []borgrec.Entry
	var recs []borgrec.GroupRecord
	for _, e := range es {
		g, _, ok := borgrec.GroupEntry(e.Qualifier)
		if !ok || g != id {
			continue
		}
		mine = append(mine, e)
		if c := o.Carrier(ctx, borgrec.SetGroups, e); c != nil && c.Group != nil {
			recs = append(recs, borgrec.GroupRecord{Commitment: c.Commitment, Record: c.Group})
		}
	}
	st, err := borgrec.ReadGroup(o.Hall, o.Origin, id, mine, recs)
	if err != nil {
		return nil, err
	}
	m := o.r.Memory
	if gseq, epoch, ok := m.Seen(o.Hall, o.Origin, id); ok && (st.Tip.Seq < gseq || st.Tip.Epoch < epoch) {
		return nil, fmt.Errorf("%w: gseq %d epoch %d, seen gseq %d epoch %d", ErrBehind, st.Tip.Seq, st.Tip.Epoch, gseq, epoch)
	}
	if err := m.See(o.Hall, o.Origin, id, st.Tip.Seq, st.Tip.Epoch); err != nil {
		return nil, err
	}
	return st, nil
}

// GroupsOf are the groups of the organization that hold key, read whole.
// A group that cannot be read is left out: it can only narrow.
func (o *Org) GroupsOf(ctx context.Context, key []byte) ([][borgrec.GroupIDLen]byte, error) {
	ids, err := o.GroupIDs()
	if err != nil {
		return nil, err
	}
	var out [][borgrec.GroupIDLen]byte
	for _, id := range ids {
		if st, err := o.Group(ctx, id); err == nil && st.Holds(key) {
			out = append(out, id)
		}
	}
	return out, nil
}

// Policy is the current entries of the policy set with the records the
// hosts answer; Record is nil where no carrier verifies. An unresolved
// policy set is an error.
func (o *Org) Policy(ctx context.Context) ([]borgrec.PolicyRecord, error) {
	es, err := o.entries(borgrec.SetPolicy)
	if err != nil {
		return nil, err
	}
	out := make([]borgrec.PolicyRecord, len(es))
	for i, e := range es {
		out[i].Entry = e
		if c := o.Carrier(ctx, borgrec.SetPolicy, e); c != nil {
			out[i].Record = c.Policy
		}
	}
	return out, nil
}

// Effective is key's effective permission set in the organization (spec
// 13.4): its bindings as a member, through the groups that hold it, and
// through kind 2 bindings to other organizations, each read by this reader
// and not followed onward. A roll or groups set that is unresolved gives
// nothing through it; an unresolved policy set is an error. Another
// organization that cannot be read gives nothing.
func (o *Org) Effective(ctx context.Context, key []byte) ([]string, error) {
	set, err := o.Policy(ctx)
	if err != nil {
		return nil, err
	}
	s := borgrec.Subject{Key: key}
	if m, err := o.Member(ctx, key); err == nil && m {
		s.Member = true
		s.Groups, _ = o.GroupsOf(ctx, key)
	}
	type ref struct {
		hall   string
		origin [borgrec.OriginLen]byte
		group  [borgrec.GroupIDLen]byte
		whole  bool
	}
	// Only a role that can give anything through kind 2 is worth a read
	// of another organization: one with a definition the reader holds and
	// at most 8 kind 2 entries, counted from the qualifiers as Effective
	// counts them. Junk bindings cost no read.
	kind2, defined := map[string]int{}, map[string]bool{}
	for _, p := range set {
		switch kind, role := borgrec.PolicyEntry(p.Entry.Qualifier); kind {
		case borgrec.KindOrgBinding:
			kind2[role]++
		case borgrec.KindDefinition:
			if p.Record != nil {
				defined[role] = true
			}
		}
	}
	in := map[ref]bool{}
	for _, p := range set {
		if p.Record == nil || p.Record.Kind != borgrec.KindOrgBinding || p.Record.ToOrg == nil {
			continue
		}
		if !defined[p.Record.Role] || kind2[p.Record.Role] > borgrec.MaxOrgBindings {
			continue
		}
		t := p.Record.ToOrg
		k := ref{hall: t.Hall, origin: t.Origin, whole: t.Group == nil}
		if t.Group != nil {
			k.group = *t.Group
		}
		if _, done := in[k]; done {
			continue
		}
		in[k] = o.r.memberOf(ctx, t, key)
	}
	s.MemberOf = func(t borgrec.OrgRef) bool {
		k := ref{hall: t.Hall, origin: t.Origin, whole: t.Group == nil}
		if t.Group != nil {
			k.group = *t.Group
		}
		return in[k]
	}
	return borgrec.Effective(o.Hall, o.Origin, s, set, o.r.now()), nil
}

// memberOf reports whether key is a current member of the organization t
// names, and of its group when it names one, by a read of that
// organization. Only its roll and groups are read: its own bindings give
// nothing elsewhere.
func (r *Reader) memberOf(ctx context.Context, t *borgrec.OrgRef, key []byte) bool {
	b, err := r.Read(ctx, t.Hall, t.Origin)
	if err != nil {
		return false
	}
	if m, err := b.Member(ctx, key); err != nil || !m {
		return false
	}
	if t.Group == nil {
		return true
	}
	st, err := b.Group(ctx, *t.Group)
	return err == nil && st.Holds(key)
}
