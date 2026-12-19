package index

import (
	"bytes"
	"context"
	"sort"

	"github.com/lightwebinc/borg/borgrec"
)

// The statuses the index reports (docs/host.md, "The index").
const (
	// Chain: borgrec's live, halted and unverified, as the host's own
	// tokens show them.
	StatusLive       = borgrec.StatusLive
	StatusHalted     = borgrec.StatusHalted
	StatusUnverified = borgrec.StatusUnverified
	// Token: on the canonical path, or voided.
	TokenPath   = "path"
	TokenVoided = borgrec.StatusVoided
	// Set at the tip: resolved, or unresolved (a root token's declared
	// root and count its fold does not give). A step on the path whose
	// lists did not fold a set changed nothing in it and is listed as
	// inconsistent for that set.
	SetResolved     = "resolved"
	SetUnresolved   = borgrec.StatusUnresolved
	SetInconsistent = "inconsistent"
	// Entry of the state at the tip: its carrier held and counting, held
	// and disagreeing with its entry (ineffective), or not held.
	EntryCurrent  = "current"
	EntryMismatch = borgrec.StatusMismatch
	EntryMissing  = "missing"
	// Group: one line, or not (the whole group fails closed).
	GroupOK       = "ok"
	GroupMismatch = "group-mismatch"
	// Group reports beside its status.
	ReportCustodyMissing = "custody-missing"
	ReportCustodyStale   = "custody-stale"
	ReportShortened      = "shortened"
)

// SetNames are the four sets by kind, as questions and answers name them.
var SetNames = [4]string{"roll", "policy", "groups", "index"}

// EntryView is one entry of a set at the tip, with what the host holds.
type EntryView struct {
	Set        borgrec.SetKind
	Commitment [32]byte
	Qualifier  []byte
	Status     string
}

// GroupView is one group of the state at the tip.
type GroupView struct {
	Group  [borgrec.GroupIDLen]byte
	Status string
	// Epoch and Seq are the line's tip when the group reads as one line.
	Epoch, Seq uint64
	// Records are the commitments of the group's current entries; Wraps
	// those the line's records name that the host holds.
	Records [][32]byte
	Wraps   [][32]byte
	// Reports are the custody and shortening reports, sorted.
	Reports []string
	// Members is the member count when the group reads.
	Members int
}

// View is what the index answers for one organization.
type View struct {
	Org Org
	// First is the seq 0 token; Have reports whether the index holds it.
	First [32]byte
	Have  bool
	// Walk is borgrec's walk over the host's tokens. Path is the canonical
	// path, seq 0 to the tip, by txid.
	Walk *borgrec.Walked
	Path [][32]byte
	// Tokens are every token of the organization the host holds, by
	// status (TokenPath or TokenVoided).
	Tokens map[[32]byte]string
	// Sets are the four sets after the tip; Inconsistent the steps on the
	// path whose lists did not fold, per set.
	Sets         *borgrec.Sets
	Inconsistent [4][][32]byte
	// State are the entries of each set after the tip, with their status.
	State [4][]EntryView
	// Groups are the groups of the groups set at the tip, by identifier.
	Groups []GroupView
	// Roots are every root key the canonical spine has had, for origins.
	Roots [][]byte
	// TipHeight is the header tip the view was computed at.
	TipHeight uint32
}

// Entries are the entries of every set, in set order.
func (v *View) Entries() []EntryView {
	var out []EntryView
	for _, s := range v.State {
		out = append(out, s...)
	}
	return out
}

// View computes the view of one organization.
func (ix *Index) View(ctx context.Context, k Org) *View {
	ht, ok := ix.headerTip(ctx)
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.view(k, ix.tipOf(ht, ok))
}

// Unresolved reports whether any set after the tip is unresolved, or the
// sets could not be folded at all (the host lacks a token the fold needs).
func (v *View) Unresolved() bool {
	if len(v.Path) == 0 {
		return false
	}
	if v.Sets == nil {
		return true
	}
	for _, r := range v.Sets.Resolved {
		if !r {
			return true
		}
	}
	return false
}

// keep caches a view of an organization the index holds a first token of.
func (ix *Index) keep(k Org, v *View) {
	if v.Have {
		ix.views[k] = v
	}
}

// Orgs are the organizations the index holds a token of, in a hall.
func (ix *Index) Orgs(hall string) []Org {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	var out []Org
	for k := range ix.members {
		if k.Hall == hall {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].Origin[:], out[j].Origin[:]) < 0 })
	return out
}

func (ix *Index) view(k Org, tip uint32) *View {
	if v := ix.views[k]; v != nil && v.TipHeight == tip {
		return v
	}
	v := &View{Org: k, Tokens: map[[32]byte]string{}, TipHeight: tip}
	v.First, v.Have = ix.firsts[k]
	hv := held{ix: ix, tip: tip}
	if v.Have {
		v.Walk = borgrec.Walk(hv, v.First)
	} else {
		v.Walk = &borgrec.Walked{Status: borgrec.StatusUnverified}
	}
	// The path is the tip's ancestry by prev: a resume's prev is the
	// latest root token, so the steps it leaves behind are off it.
	if len(v.Walk.Spine) > 0 {
		for id := v.Walk.Tip; ; {
			t := ix.tokens[id]
			if t == nil {
				break
			}
			v.Path = append(v.Path, id)
			if t.org.Seq == 0 {
				break
			}
			id = t.org.Prev
		}
		for i, j := 0, len(v.Path)-1; i < j; i, j = i+1, j-1 {
			v.Path[i], v.Path[j] = v.Path[j], v.Path[i]
		}
	}
	on := map[[32]byte]bool{}
	for _, id := range v.Path {
		on[id] = true
	}
	for _, id := range ix.members[k] {
		if on[id] {
			v.Tokens[id] = TokenPath
		} else {
			v.Tokens[id] = TokenVoided
		}
	}
	for _, id := range v.Walk.Spine {
		if t := ix.tokens[id]; t != nil {
			v.Roots = append(v.Roots, t.org.Org)
		}
	}
	if len(v.Path) == 0 {
		ix.keep(k, v)
		return v
	}
	f := borgrec.NewFolder(hv)
	sets, ok := f.After(v.Walk.Tip)
	if !ok {
		// The fold needs a token the host lacks (a voided base): every set
		// is unresolved, never absent.
		v.Sets = &borgrec.Sets{}
		ix.keep(k, v)
		return v
	}
	v.Sets = sets
	// Steps on the path whose lists did not fold, set by set.
	for i, id := range v.Path {
		t := ix.tokens[id]
		if i == 0 || t.org.IsRoot() {
			continue
		}
		before, ok := f.After(v.Path[i-1])
		if !ok {
			continue
		}
		for s := borgrec.SetRoll; s <= borgrec.SetIndex; s++ {
			if !before.Resolved[s] {
				continue
			}
			if _, folds := borgrec.Fold(before.State[s], &t.org.Sets[s]); !folds {
				v.Inconsistent[s] = append(v.Inconsistent[s], id)
			}
		}
	}
	for s := borgrec.SetRoll; s <= borgrec.SetIndex; s++ {
		if !sets.Resolved[s] {
			continue
		}
		for _, e := range sets.State[s].Entries() {
			ev := EntryView{Set: s, Commitment: e.Commitment, Qualifier: e.Qualifier, Status: EntryMissing}
			if c := ix.carriers[e.Commitment]; c != nil {
				ev.Status = EntryMismatch
				if c.c.Counts(s, e, k.Hall, k.Origin) {
					ev.Status = EntryCurrent
				}
			}
			v.State[s] = append(v.State[s], ev)
		}
	}
	if sets.Resolved[borgrec.SetGroups] {
		v.Groups = ix.groups(k, v, f)
	}
	ix.keep(k, v)
	return v
}

// groups reads each group of the groups set at the tip as borgrec reads
// it, and adds the host's reports: the custody key of the latest root
// missing, that of an earlier root of the spine still a member, and a line
// shorter than the longest any token on the path committed.
func (ix *Index) groups(k Org, v *View, f *borgrec.Folder) []GroupView {
	entries := v.Sets.State[borgrec.SetGroups].Entries()
	byGroup := map[[borgrec.GroupIDLen]byte][]borgrec.Entry{}
	var ids [][borgrec.GroupIDLen]byte
	for _, e := range entries {
		g, _, ok := borgrec.GroupEntry(e.Qualifier)
		if !ok {
			continue
		}
		if _, seen := byGroup[g]; !seen {
			ids = append(ids, g)
		}
		byGroup[g] = append(byGroup[g], e)
	}
	sort.Slice(ids, func(i, j int) bool { return bytes.Compare(ids[i][:], ids[j][:]) < 0 })
	var custody []byte
	var earlier [][]byte
	for i, root := range v.Roots {
		key, err := borgrec.CustodyKey(root)
		if err != nil {
			continue
		}
		if i == len(v.Roots)-1 {
			custody = key
		} else if !bytes.Equal(root, v.Roots[len(v.Roots)-1]) {
			earlier = append(earlier, key)
		}
	}
	// The longest line of each group any token on the path committed.
	longest := map[[borgrec.GroupIDLen]byte]int{}
	for _, id := range v.Path {
		st, ok := f.After(id)
		if !ok || !st.Resolved[borgrec.SetGroups] {
			continue
		}
		n := map[[borgrec.GroupIDLen]byte]int{}
		for _, e := range st.State[borgrec.SetGroups].Entries() {
			if g, _, ok := borgrec.GroupEntry(e.Qualifier); ok {
				n[g]++
			}
		}
		for g, c := range n {
			if c > longest[g] {
				longest[g] = c
			}
		}
	}
	var out []GroupView
	for _, g := range ids {
		gv := GroupView{Group: g, Status: GroupMismatch}
		var recs []borgrec.GroupRecord
		for _, e := range byGroup[g] {
			gv.Records = append(gv.Records, e.Commitment)
			if c := ix.carriers[e.Commitment]; c != nil && c.c.Kind == borgrec.KindGroup {
				recs = append(recs, borgrec.GroupRecord{Commitment: e.Commitment, Record: c.c.Group})
			}
		}
		if len(byGroup[g]) < longest[g] {
			gv.Reports = append(gv.Reports, ReportShortened)
		}
		st, err := borgrec.ReadGroup(k.Hall, k.Origin, g, byGroup[g], recs)
		if err == nil {
			gv.Status, gv.Epoch, gv.Seq, gv.Members = GroupOK, st.Tip.Epoch, st.Tip.Seq, len(st.Members)
			if custody != nil && !st.Holds(custody) {
				gv.Reports = append(gv.Reports, ReportCustodyMissing)
			}
			for _, old := range earlier {
				if st.Holds(old) {
					gv.Reports = append(gv.Reports, ReportCustodyStale)
					break
				}
			}
			for _, r := range st.Line {
				for _, w := range r.Record.Wraps {
					if ix.carriers[w] != nil {
						gv.Wraps = append(gv.Wraps, w)
					}
				}
			}
		}
		sort.Strings(gv.Reports)
		out = append(out, gv)
	}
	return out
}

// Origins are the origins in hall whose canonical spine has had key as a
// root key, ascending.
func (ix *Index) Origins(ctx context.Context, hall string, key []byte) [][borgrec.OriginLen]byte {
	ht, ok := ix.headerTip(ctx)
	ix.mu.Lock()
	defer ix.mu.Unlock()
	tip := ix.tipOf(ht, ok)
	var out [][borgrec.OriginLen]byte
	for k := range ix.members {
		if k.Hall != hall {
			continue
		}
		for _, r := range ix.view(k, tip).Roots {
			if bytes.Equal(r, key) {
				out = append(out, k.Origin)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out
}

// KnownOrgs are the organizations in hall the index holds a token or a
// carrier of.
func (ix *Index) KnownOrgs(hall string) []Org {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	seen := map[Org]bool{}
	for k := range ix.members {
		if k.Hall == hall {
			seen[k] = true
		}
	}
	for _, c := range ix.carriers {
		if c.c.Head.Hall == hall {
			seen[Org{Hall: hall, Origin: c.c.Head.Origin}] = true
		}
	}
	out := make([]Org, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].Origin[:], out[j].Origin[:]) < 0 })
	return out
}

// Lacking are the commitments an organization's state after the tip names
// that the index does not hold, ascending: the entries of every set, or
// with wraps the wraps its held group records name.
func (ix *Index) Lacking(ctx context.Context, k Org, wraps bool) [][32]byte {
	ht, ok := ix.headerTip(ctx)
	ix.mu.Lock()
	defer ix.mu.Unlock()
	v := ix.view(k, ix.tipOf(ht, ok))
	var out [][32]byte
	for _, e := range v.Entries() {
		if !wraps {
			if e.Status == EntryMissing {
				out = append(out, e.Commitment)
			}
			continue
		}
		if e.Set != borgrec.SetGroups {
			continue
		}
		if c := ix.carriers[e.Commitment]; c != nil && c.c.Kind == borgrec.KindGroup {
			for _, w := range c.c.Group.Wraps {
				if ix.carriers[w] == nil {
					out = append(out, w)
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out
}

// MissingRefs are the tokens the organization's held tokens name as their
// prev or base that the index lacks, ascending: voided tokens a fold needs
// (a resume or a recovery may fold on one), which no path answers.
func (ix *Index) MissingRefs(k Org) [][32]byte {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	seen := map[[32]byte]bool{}
	var out [][32]byte
	for _, id := range ix.members[k] {
		o := ix.tokens[id].org
		if o.Seq == 0 {
			continue
		}
		for _, r := range [][32]byte{o.Prev, o.Base} {
			if ix.tokens[r] == nil && !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out
}
