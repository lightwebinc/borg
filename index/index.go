package index

import (
	"bytes"
	"context"
	"sort"
	"sync"
	"time"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
)

// The retention floors and the cap (docs/host.md, "Retention").
const (
	// CurrentFloor is how long a host keeps a committed carrier after it
	// stops being current, at least.
	CurrentFloor = 31 * 24 * time.Hour
	// UncommittedFloor is how long a host keeps a carrier no token has
	// committed, at least, unless the cap pushes it out.
	UncommittedFloor = 24 * time.Hour
	// Cap is how many uncommitted carriers a host keeps per funding
	// outpoint: the lowest commitments.
	Cap = 8
)

// Tipper is the host's header tip: the height a walk takes as the chain's
// (a chaintracker.ChainTracker is one).
type Tipper interface {
	CurrentHeight(ctx context.Context) (uint32, error)
}

// Options configure an Index.
type Options struct {
	// Headers gives the header tip the recovery choice is settled against.
	Headers Tipper
	// Now is the clock retention reads; time.Now when nil.
	Now func() time.Time
	// Retain and Uncommitted are the retention periods, at least the
	// floors; zero takes the floor.
	Retain, Uncommitted time.Duration
}

// Org is an organization: [hall, origin].
type Org struct {
	Hall   string
	Origin [borgrec.OriginLen]byte
}

type token struct {
	tx       *transaction.Transaction
	txid     [32]byte
	height   uint32
	org      *borgrec.Org
	kind     TokenKind
	admitted time.Time
}

type carrier struct {
	c        *borgrec.Carrier
	tx       *transaction.Transaction
	admitted time.Time
	// current is when the carrier was last seen current, or committed
	// when it never was: the retention clock of a committed carrier.
	current time.Time
}

// Index is a host's index of the halls it carries. Its methods are safe
// for concurrent use.
type Index struct {
	o   Options
	now func() time.Time

	mu     sync.Mutex
	tokens map[[32]byte]*token
	// spends are the outpoints admitted tokens spend, by the token.
	spends map[[borgrec.OriginLen]byte][32]byte
	// firsts are the seq 0 tokens by organization; members every token of
	// an organization.
	firsts  map[Org][32]byte
	members map[Org][][32]byte
	// carriers by commitment; funding the carriers by the outpoint they
	// spend; added the commitments any admitted token's add lists name.
	carriers map[[32]byte]*carrier
	funding  map[[borgrec.OriginLen]byte][][32]byte
	added    map[[32]byte]bool
	// views are the computed views by organization, dropped when one of
	// its tokens arrives and at every prune.
	views map[Org]*View
}

// New is an empty index.
func New(o Options) *Index {
	if o.Retain < CurrentFloor {
		o.Retain = CurrentFloor
	}
	if o.Uncommitted < UncommittedFloor {
		o.Uncommitted = UncommittedFloor
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	return &Index{o: o, now: now, tokens: map[[32]byte]*token{}, spends: map[[borgrec.OriginLen]byte][32]byte{},
		firsts: map[Org][32]byte{}, members: map[Org][][32]byte{}, carriers: map[[32]byte]*carrier{},
		funding: map[[borgrec.OriginLen]byte][][32]byte{}, added: map[[32]byte]bool{}, views: map[Org]*View{}}
}

func orgOf(o *borgrec.Org) Org { return Org{Hall: o.Hall, Origin: o.Origin} }

// Gate is the cap: whether the index would keep the carrier c, and the
// commitment it would push out to make room (zero when none). An
// uncommitted carrier past the cap whose commitment is not below every one
// kept is refused, not yet (ErrCap): once a token commits it, it is kept.
func (ix *Index) Gate(c *borgrec.Carrier) (evict [32]byte, err error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.gate(c)
}

func (ix *Index) gate(c *borgrec.Carrier) (evict [32]byte, err error) {
	if ix.carriers[c.Commitment] != nil || ix.committed(c.Commitment, c) {
		return evict, nil
	}
	var un [][32]byte
	for _, id := range ix.funding[c.Funding] {
		if h := ix.carriers[id]; h != nil && !ix.committed(id, h.c) {
			un = append(un, id)
		}
	}
	if len(un) < Cap {
		return evict, nil
	}
	sort.Slice(un, func(i, j int) bool { return bytes.Compare(un[i][:], un[j][:]) < 0 })
	highest := un[len(un)-1]
	if bytes.Compare(c.Commitment[:], highest[:]) >= 0 {
		return evict, ErrCap
	}
	return highest, nil
}

// committed reports whether a token the index holds has committed the
// carrier: an add list names it; for a wrap, a committed group record
// names it.
func (ix *Index) committed(id [32]byte, c *borgrec.Carrier) bool {
	if ix.added[id] {
		return true
	}
	if c == nil || c.Kind != borgrec.KindWrap {
		return false
	}
	for gid, h := range ix.carriers {
		if h.c.Kind != borgrec.KindGroup || !ix.added[gid] {
			continue
		}
		for _, w := range h.c.Group.Wraps {
			if w == id {
				return true
			}
		}
	}
	return false
}

// KindOf is which token rule a token is under, from its record and inputs.
func KindOf(tx *transaction.Transaction, o *borgrec.Org) TokenKind {
	switch {
	case o.Seq == 0:
		return TokFirst
	case o.IsRecovery():
		return TokRecovery
	case o.IsRoot():
		if len(tx.Inputs) > 0 && tx.Inputs[0].SourceTXID != nil && [32]byte(*tx.Inputs[0].SourceTXID) == o.Prev && tx.Inputs[0].SourceTxOutIndex == borgrec.VoutToken {
			return TokRootStep
		}
		return TokResume
	}
	return TokStep
}

// AddToken indexes an admitted token. at is when it was admitted.
func (ix *Index) AddToken(tx *transaction.Transaction, at time.Time) {
	tok, err := borgrec.ReadToken(tx)
	if err != nil {
		return
	}
	id := borgrec.Txid(tx)
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.tokens[id] != nil {
		return
	}
	var h uint32
	if tx.MerklePath != nil {
		h = tx.MerklePath.BlockHeight
	}
	t := &token{tx: tx, txid: id, height: h, org: tok.Org, kind: KindOf(tx, tok.Org), admitted: at}
	ix.tokens[id] = t
	for _, in := range tx.Inputs {
		var src [32]byte
		if in.SourceTXID != nil {
			copy(src[:], in.SourceTXID[:])
		}
		ix.spends[borgrec.Outpoint(src, in.SourceTxOutIndex)] = id
	}
	k := orgOf(tok.Org)
	if tok.Org.Seq == 0 {
		ix.firsts[k] = id
	}
	ix.members[k] = append(ix.members[k], id)
	for s := range tok.Org.Sets {
		for _, e := range tok.Org.Sets[s].Add {
			if !ix.added[e.Commitment] {
				ix.added[e.Commitment] = true
				if c := ix.carriers[e.Commitment]; c != nil && c.current.Before(at) {
					c.current = at
				}
			}
		}
	}
	delete(ix.views, k)
}

// AddCarrier indexes an admitted carrier; it returns the commitment the
// cap pushed out, if any, which the host deletes from its storage. A
// carrier the cap refuses is not indexed (ErrCap).
func (ix *Index) AddCarrier(tx *transaction.Transaction, c *borgrec.Carrier, at time.Time) (evicted [32]byte, err error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.carriers[c.Commitment] != nil {
		return evicted, nil
	}
	if evicted, err = ix.gate(c); err != nil {
		return evicted, err
	}
	if evicted != ([32]byte{}) {
		ix.drop(evicted)
	}
	ix.carriers[c.Commitment] = &carrier{c: c, tx: tx, admitted: at, current: at}
	ix.funding[c.Funding] = append(ix.funding[c.Funding], c.Commitment)
	ix.views = map[Org]*View{}
	return evicted, nil
}

// Drop forgets a carrier.
func (ix *Index) Drop(id [32]byte) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.drop(id)
}

func (ix *Index) drop(id [32]byte) {
	c := ix.carriers[id]
	if c == nil {
		return
	}
	delete(ix.carriers, id)
	list := ix.funding[c.c.Funding]
	for i, x := range list {
		if x == id {
			list = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(ix.funding, c.c.Funding)
	} else {
		ix.funding[c.c.Funding] = list
	}
	ix.views = map[Org]*View{}
}

// HasToken and HasCarrier report what the index holds.
func (ix *Index) HasToken(id [32]byte) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.tokens[id] != nil
}

// HasCarrier reports a carrier the index holds.
func (ix *Index) HasCarrier(id [32]byte) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.carriers[id] != nil
}

// Counts are what the index holds.
type Counts struct {
	Tokens, Orgs, Carriers, Uncommitted int
}

// Counts counts what the index holds.
func (ix *Index) Counts() Counts {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	n := Counts{Tokens: len(ix.tokens), Orgs: len(ix.members), Carriers: len(ix.carriers)}
	for id, c := range ix.carriers {
		if !ix.committed(id, c.c) {
			n.Uncommitted++
		}
	}
	return n
}

// Prune applies retention at the index's clock and returns the carriers it
// dropped, which the host deletes from its storage. A committed carrier is
// kept while the state after its organization's tip holds it, and Retain
// after a prune last saw it there (or after it was committed, when no
// prune ever did); an uncommitted one Uncommitted after it arrived.
// Tokens are kept for the host's life, voided ones too: a resume or a
// recovery may name one as its base.
func (ix *Index) Prune(ctx context.Context) [][32]byte {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	now := ix.now()
	ix.views = map[Org]*View{}
	for k := range ix.members {
		v := ix.view(ctx, k)
		// Every carrier the state after the tip commits is kept, whether
		// it counts or not (mismatch): a host never drops a carrier while
		// it is committed.
		for _, e := range v.Entries() {
			if c := ix.carriers[e.Commitment]; c != nil {
				c.current = now
			}
		}
		for _, g := range v.Groups {
			for _, w := range g.Wraps {
				if c := ix.carriers[w]; c != nil {
					c.current = now
				}
			}
		}
	}
	var out [][32]byte
	for id, c := range ix.carriers {
		if ix.committed(id, c.c) {
			if now.Sub(c.current) >= ix.o.Retain {
				out = append(out, id)
			}
		} else if now.Sub(c.admitted) >= ix.o.Uncommitted {
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	for _, id := range out {
		ix.drop(id)
	}
	return out
}

// tipHeight is the header tip, or the highest token held when the headers
// do not answer: settling the recovery choice on a lower tip only waits
// longer.
func (ix *Index) tipHeight(ctx context.Context) uint32 {
	if ix.o.Headers != nil {
		if h, err := ix.o.Headers.CurrentHeight(ctx); err == nil {
			return h
		}
	}
	var h uint32
	for _, t := range ix.tokens {
		if t.height > h {
			h = t.height
		}
	}
	return h
}

// held is the index as a borgrec.View: the tokens it admitted with their
// heights, and the spends those tokens make. It answers every outpoint:
// "unspent" means no token the host holds spends it. That is the host's
// knowledge, never a reader's spend source.
type held struct {
	ix  *Index
	tip uint32
}

func (h held) Tx(id [32]byte) (*transaction.Transaction, uint32, bool) {
	t := h.ix.tokens[id]
	if t == nil {
		return nil, 0, false
	}
	return t.tx, t.height, true
}

func (h held) Spender(o [borgrec.OriginLen]byte) ([32]byte, bool, bool) {
	id, ok := h.ix.spends[o]
	return id, ok, true
}

func (h held) Tip() uint32 { return h.tip }

// Submit admits one submission (Admit) and indexes it, as a host does when
// the engine stores what the topic manager admitted: the cap is applied
// to an uncommitted carrier first. It returns the admission and the
// commitment the cap pushed out, if any.
func (ix *Index) Submit(ctx context.Context, raw []byte, held []uint32, h Host) (*Admission, [32]byte, error) {
	var none [32]byte
	a, err := Admit(ctx, raw, held, h)
	if err != nil {
		return nil, none, err
	}
	if a.Token != nil {
		ix.AddToken(a.Tx, ix.now())
		return a, none, nil
	}
	evicted, err := ix.AddCarrier(a.Tx, a.Carrier, ix.now())
	if err != nil {
		return nil, none, err
	}
	return a, evicted, nil
}
