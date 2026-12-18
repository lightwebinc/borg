package index

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/lightwebinc/borg/borgrec"
)

// The lookup classes of ls_borg (docs/host.md, "Questions and answers").
const (
	ClassOrg     = "org"
	ClassPath    = "path"
	ClassSet     = "set"
	ClassCarrier = "carrier"
	ClassGroup   = "group"
	ClassOrigins = "origins"
	ClassToken   = "token"
)

// Classes are the lookup classes, in docs/host.md's order.
var Classes = []string{ClassOrg, ClassPath, ClassSet, ClassCarrier, ClassGroup, ClassOrigins, ClassToken}

// The page bounds.
const (
	MaxPath    = 256
	MaxEntries = 1024
)

// ErrQuestion is a question the service refuses: unknown class, a field
// the class does not take or lacks, or a value that breaks its form.
var ErrQuestion = errors.New("index: the question breaks its form")

// Question is one question of ls_borg, the query of a BRC-24 lookup. Every
// class names the organization by [hall, origin], but origins, which names
// [hall, key]. Hexadecimal is lowercase. A field the class does not take
// is refused.
type Question struct {
	Class      string `json:"class"`
	Hall       string `json:"hall"`
	Origin     string `json:"origin,omitempty"`
	Key        string `json:"key,omitempty"`
	Commitment string `json:"commitment,omitempty"`
	Group      string `json:"group,omitempty"`
	Set        string `json:"set,omitempty"`
	Token      string `json:"token,omitempty"`
	After      string `json:"after,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// Parsed is a question with its values read.
type Parsed struct {
	Question
	Org        Org
	Key        []byte
	Commitment [32]byte
	Group      [borgrec.GroupIDLen]byte
	SetKind    borgrec.SetKind
	Token      [32]byte
	HasToken   bool
	After      [32]byte
	HasAfter   bool
}

func lowerHex(s string, n int) ([]byte, bool) {
	if len(s) != 2*n {
		return nil, false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return nil, false
		}
	}
	b, err := hex.DecodeString(s)
	return b, err == nil
}

// ParseQuestion reads a query: one JSON object, the fields its class
// takes and no other.
func ParseQuestion(raw []byte) (*Parsed, error) {
	present, err := scanQuestion(raw)
	if err != nil {
		return nil, err
	}
	var q Question
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrQuestion, err)
	}
	p := &Parsed{Question: q}
	if borgrec.CheckHall(q.Hall) != nil {
		return nil, fmt.Errorf("%w: hall", ErrQuestion)
	}
	p.Org.Hall = q.Hall
	var takes map[string]bool
	switch q.Class {
	case ClassOrg:
		takes = map[string]bool{"origin": true}
	case ClassPath:
		takes = map[string]bool{"origin": true, "token": true, "limit": true}
	case ClassSet:
		takes = map[string]bool{"origin": true, "set": true, "token": true, "after": true, "limit": true}
	case ClassCarrier:
		takes = map[string]bool{"origin": true, "commitment": true}
	case ClassGroup:
		takes = map[string]bool{"origin": true, "group": true}
	case ClassOrigins:
		takes = map[string]bool{"key": true}
	case ClassToken:
		takes = map[string]bool{"token": true}
	default:
		return nil, fmt.Errorf("%w: class %q", ErrQuestion, q.Class)
	}
	for f := range present {
		if f != "class" && f != "hall" && !takes[f] {
			return nil, fmt.Errorf("%w: %s does not take %s", ErrQuestion, q.Class, f)
		}
	}
	if takes["origin"] {
		b, ok := lowerHex(q.Origin, borgrec.OriginLen)
		if !ok {
			return nil, fmt.Errorf("%w: origin", ErrQuestion)
		}
		copy(p.Org.Origin[:], b)
	}
	if takes["key"] {
		b, ok := lowerHex(q.Key, 33)
		if !ok || borgrec.CheckIdentity(b) != nil {
			return nil, fmt.Errorf("%w: key", ErrQuestion)
		}
		p.Key = b
	}
	if takes["commitment"] {
		b, ok := lowerHex(q.Commitment, 32)
		if !ok {
			return nil, fmt.Errorf("%w: commitment", ErrQuestion)
		}
		copy(p.Commitment[:], b)
	}
	if takes["group"] {
		b, ok := lowerHex(q.Group, borgrec.GroupIDLen)
		if !ok {
			return nil, fmt.Errorf("%w: group", ErrQuestion)
		}
		copy(p.Group[:], b)
	}
	if takes["set"] {
		found := false
		for k, n := range SetNames {
			if n == q.Set {
				p.SetKind, found = borgrec.SetKind(k), true
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: set", ErrQuestion)
		}
	}
	if q.Class == ClassToken && !present["token"] {
		return nil, fmt.Errorf("%w: token", ErrQuestion)
	}
	if present["token"] {
		b, ok := lowerHex(q.Token, 32)
		if !ok {
			return nil, fmt.Errorf("%w: token", ErrQuestion)
		}
		copy(p.Token[:], b)
		p.HasToken = true
	}
	if present["after"] {
		b, ok := lowerHex(q.After, 32)
		if !ok {
			return nil, fmt.Errorf("%w: after", ErrQuestion)
		}
		copy(p.After[:], b)
		p.HasAfter = true
	}
	most := MaxPath
	if q.Class == ClassSet {
		most = MaxEntries
	}
	if present["limit"] && (q.Limit < 1 || q.Limit > most) {
		return nil, fmt.Errorf("%w: limit", ErrQuestion)
	}
	return p, nil
}

// Output is one output an answer names, with its context: the output's
// transaction is hydrated from the host's storage, with its proof.
type Output struct {
	Txid    [32]byte
	Vout    uint32
	Context map[string]any
}

// Answer is the answer to one question: outputs (an output list) for org,
// path, carrier and group; Result (freeform JSON) for set and origins.
type Answer struct {
	Outputs []Output
	Result  any
}

func hx(b []byte) string { return hex.EncodeToString(b) }

// Answer answers a parsed question.
func (ix *Index) Answer(ctx context.Context, p *Parsed) (*Answer, error) {
	switch p.Class {
	case ClassOrigins:
		out := []string{}
		for _, o := range ix.Origins(ctx, p.Org.Hall, p.Key) {
			out = append(out, hx(o[:]))
		}
		return &Answer{Result: map[string]any{"origins": out}}, nil
	case ClassCarrier:
		return ix.answerCarrier(ctx, p), nil
	case ClassToken:
		return ix.answerToken(ctx, p), nil
	}
	ht, hok := ix.headerTip(ctx)
	ix.mu.Lock()
	defer ix.mu.Unlock()
	v := ix.view(p.Org, ix.tipOf(ht, hok))
	switch p.Class {
	case ClassOrg:
		a := &Answer{Outputs: []Output{}}
		if len(v.Path) == 0 {
			return a, nil
		}
		root, tip := v.Walk.Root(), v.Walk.Tip
		ctxOf := func(id [32]byte, role string) map[string]any {
			t := ix.tokens[id]
			return map[string]any{"role": role, "status": v.Walk.Status, "seq": t.org.Seq, "height": t.height}
		}
		a.Outputs = append(a.Outputs, Output{Txid: root, Context: ctxOf(root, "root")})
		if tip != root {
			a.Outputs = append(a.Outputs, Output{Txid: tip, Context: ctxOf(tip, "tip")})
		} else {
			a.Outputs[0].Context["role"] = "root-tip"
		}
		return a, nil
	case ClassPath:
		a := &Answer{Outputs: []Output{}}
		if len(v.Path) == 0 {
			return a, nil
		}
		from := v.Path[0]
		if p.HasToken {
			from = p.Token
		}
		start := -1
		for i, id := range v.Path {
			if id == from {
				start = i
			}
		}
		if start < 0 {
			return a, nil
		}
		limit := p.Limit
		if limit == 0 {
			limit = MaxPath
		}
		end := start + limit
		if end > len(v.Path) {
			end = len(v.Path)
		}
		for i := start; i < end; i++ {
			t := ix.tokens[v.Path[i]]
			c := map[string]any{"seq": t.org.Seq, "height": t.height, "status": v.Walk.Status}
			if i == end-1 && end < len(v.Path) {
				c["more"] = true
			}
			a.Outputs = append(a.Outputs, Output{Txid: v.Path[i], Context: c})
		}
		return a, nil
	case ClassSet:
		return ix.answerSet(p, v), nil
	case ClassGroup:
		a := &Answer{Outputs: []Output{}}
		for _, g := range v.Groups {
			if g.Group != p.Group {
				continue
			}
			for _, id := range g.Records {
				c := ix.carriers[id]
				if c == nil {
					continue
				}
				ctx := map[string]any{"kind": "record", "status": g.Status}
				if c.c.Kind == borgrec.KindGroup {
					ctx["gseq"], ctx["epoch"] = c.c.Group.Seq, c.c.Group.Epoch
				}
				if len(g.Reports) > 0 {
					ctx["reports"] = g.Reports
				}
				a.Outputs = append(a.Outputs, Output{Txid: id, Context: ctx})
			}
			for _, id := range g.Wraps {
				a.Outputs = append(a.Outputs, Output{Txid: id, Context: map[string]any{"kind": "wrap", "status": g.Status}})
			}
		}
		return a, nil
	}
	return nil, fmt.Errorf("%w: class %q", ErrQuestion, p.Class)
}

// answerToken answers any token the index holds by txid, in the hall
// asked, voided ones included: a reader folding a chain needs the base a
// resume voided, which no path answers.
func (ix *Index) answerToken(ctx context.Context, p *Parsed) *Answer {
	ht, hok := ix.headerTip(ctx)
	ix.mu.Lock()
	defer ix.mu.Unlock()
	a := &Answer{Outputs: []Output{}}
	t := ix.tokens[p.Token]
	if t == nil || t.org.Hall != p.Org.Hall {
		return a
	}
	k := orgOf(t.org)
	v := ix.view(k, ix.tipOf(ht, hok))
	a.Outputs = append(a.Outputs, Output{Txid: p.Token, Context: map[string]any{"origin": hx(k.Origin[:]), "seq": t.org.Seq,
		"height": t.height, "kind": string(t.kind), "status": v.Tokens[p.Token]}})
	return a
}

// answerCarrier answers a carrier by commitment, committed or not, when it
// is of the organization asked.
func (ix *Index) answerCarrier(ctx context.Context, p *Parsed) *Answer {
	ht, hok := ix.headerTip(ctx)
	ix.mu.Lock()
	defer ix.mu.Unlock()
	a := &Answer{Outputs: []Output{}}
	c := ix.carriers[p.Commitment]
	if c == nil || !c.c.Head.Of(p.Org.Hall, p.Org.Origin) {
		return a
	}
	status := "uncommitted"
	if ix.committed(p.Commitment, c.c) {
		status = "committed"
		for _, e := range ix.view(p.Org, ix.tipOf(ht, hok)).Entries() {
			if e.Commitment == p.Commitment {
				status = e.Status
			}
		}
	}
	a.Outputs = append(a.Outputs, Output{Txid: p.Commitment, Context: map[string]any{"kind": string(c.c.Kind), "status": status}})
	return a
}

// SetAnswer is the freeform answer of the set class.
type SetAnswer struct {
	Token    string     `json:"token"`
	Set      string     `json:"set"`
	Count    uint64     `json:"count"`
	Root     string     `json:"root"`
	Resolved bool       `json:"resolved"`
	Entries  []SetEntry `json:"entries"`
	Next     string     `json:"next,omitempty"`
}

// SetEntry is one entry of a set answer.
type SetEntry struct {
	Commitment string `json:"commitment"`
	Qualifier  string `json:"qualifier"`
	Status     string `json:"status"`
}

// answerSet answers the entries of one set after a token of the
// organization (the tip when none is named; a voided token may be named),
// ascending by commitment, a page at a time. An unresolved set has no
// entries.
func (ix *Index) answerSet(p *Parsed, v *View) *Answer {
	if len(v.Path) == 0 {
		return &Answer{Result: nil}
	}
	at := v.Walk.Tip
	if p.HasToken {
		at = p.Token
	}
	t := ix.tokens[at]
	if t == nil || orgOf(t.org) != p.Org {
		return &Answer{Result: nil}
	}
	// A fold that needs a token the host lacks leaves the set unresolved,
	// never absent.
	sets, ok := borgrec.NewFolder(held{ix: ix, tip: v.TipHeight}).After(at)
	out := &SetAnswer{Token: hx(at[:]), Set: SetNames[p.SetKind], Resolved: ok && sets.Resolved[p.SetKind], Entries: []SetEntry{}}
	if !out.Resolved {
		// The token's declaration, which no fold the host holds gives.
		f := t.org.Sets[p.SetKind]
		out.Count, out.Root = f.Count, hx(f.Root[:])
		return &Answer{Result: out}
	}
	// The state, which a step whose lists did not fold leaves as it was.
	root := sets.State[p.SetKind].Root()
	out.Count, out.Root = uint64(len(sets.State[p.SetKind])), hx(root[:])
	entries := sets.State[p.SetKind].Entries()
	sort.Slice(entries, func(i, j int) bool { return bytes.Compare(entries[i].Commitment[:], entries[j].Commitment[:]) < 0 })
	limit := p.Limit
	if limit == 0 {
		limit = MaxEntries
	}
	for _, e := range entries {
		if p.HasAfter && bytes.Compare(e.Commitment[:], p.After[:]) <= 0 {
			continue
		}
		if len(out.Entries) == limit {
			last := out.Entries[len(out.Entries)-1].Commitment
			out.Next = last
			break
		}
		st := EntryMissing
		if c := ix.carriers[e.Commitment]; c != nil {
			st = EntryMismatch
			if c.c.Counts(p.SetKind, e, p.Org.Hall, p.Org.Origin) {
				st = EntryCurrent
			}
		}
		out.Entries = append(out.Entries, SetEntry{Commitment: hx(e.Commitment[:]), Qualifier: hx(e.Qualifier), Status: st})
	}
	return &Answer{Result: out}
}

// questionFields are the field names of a question, each spelled exactly
// so: one question has one spelling.
var questionFields = map[string]bool{"class": true, "hall": true, "origin": true, "key": true, "commitment": true,
	"group": true, "set": true, "token": true, "after": true, "limit": true}

// scanQuestion holds raw to the one spelling of a question: one JSON object
// whose keys are exact, lowercase field names, each at most once, every
// value a string except limit, an integer; nothing after the object. It
// returns the fields present, whatever their value.
func scanQuestion(raw []byte) (map[string]bool, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("%w: not one object", ErrQuestion)
	}
	present := map[string]bool{}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrQuestion, err)
		}
		k, _ := t.(string)
		if !questionFields[k] {
			return nil, fmt.Errorf("%w: unknown field %q", ErrQuestion, k)
		}
		if present[k] {
			return nil, fmt.Errorf("%w: %s twice", ErrQuestion, k)
		}
		present[k] = true
		v, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrQuestion, err)
		}
		if k == "limit" {
			n, ok := v.(json.Number)
			if _, err := n.Int64(); !ok || err != nil {
				return nil, fmt.Errorf("%w: limit is not an integer", ErrQuestion)
			}
		} else if _, ok := v.(string); !ok {
			return nil, fmt.Errorf("%w: %s is not a string", ErrQuestion, k)
		}
	}
	if _, err := d.Token(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrQuestion, err)
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("%w: more than one value", ErrQuestion)
	}
	return present, nil
}
