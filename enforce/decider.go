package enforce

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/reader"
)

// Reasons a verdict gives. A deny names the first rule that stopped it.
const (
	ReasonAllowed    = "allowed"
	ReasonNotHeld    = "not-held"   // the subject does not hold the permission
	ReasonAsk        = "ask"        // the permission asked is not a full permission
	ReasonNoOrg      = "no-org"     // no organization spends the origin
	ReasonUnverified = "unverified" // the read has no positive answer
	ReasonRollback   = "rollback"   // the answer does not descend from the chain held
	ReasonUnresolved = "unresolved" // the policy set is unresolved
	ReasonHalted     = "halted"     // strict: the chain is halted
	ReasonPending    = "pending"    // strict: an unmined spend of the tip's token output
	ReasonNoReader   = "no-reader"  // no headers or no spend source
	ReasonUnsigned   = "unsigned"   // Enforcer: the receipt could not be signed
)

// decision is one verdict and the read it rests on.
type decision struct {
	allow  bool
	reason string
	org    *reader.Org
}

// decide is the whole procedure for one subject and one permission in the
// organization [hall, origin]: read it to its canonical tip (deny unless
// live or halted), apply strict, and ask the effective set. It fails
// closed: every error is a deny with its reason.
func decide(ctx context.Context, r *reader.Reader, hall string, origin [borgrec.OriginLen]byte, subject []byte, permission string, strict bool) (decision, error) {
	if _, err := borgrec.Asked(permission); err != nil {
		return decision{reason: ReasonAsk}, err
	}
	o, err := r.Read(ctx, hall, origin)
	if err != nil {
		d := decision{reason: ReasonUnverified, org: o}
		switch {
		case errors.Is(err, reader.ErrNoOrg):
			d.reason = ReasonNoOrg
		case errors.Is(err, reader.ErrRollback):
			d.reason = ReasonRollback
		case errors.Is(err, reader.ErrNoReader):
			d.reason = ReasonNoReader
		}
		return d, err
	}
	// Read answers a nil error only for a live or a halted chain.
	switch {
	case strict && o.Status == borgrec.StatusHalted:
		return decision{reason: ReasonHalted, org: o}, nil
	case strict && o.Pending:
		return decision{reason: ReasonPending, org: o}, nil
	}
	eff, err := o.Effective(ctx, subject)
	if err != nil {
		if errors.Is(err, reader.ErrUnresolved) {
			return decision{reason: ReasonUnresolved, org: o}, err
		}
		return decision{reason: ReasonUnverified, org: o}, err
	}
	ok, err := borgrec.Allows(eff, permission)
	if err != nil {
		return decision{reason: ReasonAsk, org: o}, err
	}
	if !ok {
		return decision{reason: ReasonNotHeld, org: o}, nil
	}
	return decision{allow: true, reason: ReasonAllowed, org: o}, nil
}

// DefaultAllowFor and DefaultDenyFor are how long a Decider reuses a
// verdict when its own durations are zero.
const (
	DefaultAllowFor = 30 * time.Second
	DefaultDenyFor  = 5 * time.Second
)

// Decider decides for a service that keeps no receipt, for any
// organization named: a DNS renderer admitting writers by a permission,
// say. Make one and keep it.
type Decider struct {
	Reader *reader.Reader
	// Strict denies while the chain is halted or its tip's token output
	// has an unmined spend.
	Strict bool
	// AllowFor and DenyFor are how long an allow and a deny are reused.
	// A verdict reached on an error is never reused.
	AllowFor, DenyFor time.Duration
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu    sync.Mutex
	cache map[cacheKey]cached
}

type cacheKey struct {
	hall       string
	origin     [borgrec.OriginLen]byte
	subject    string
	permission string
}

type cached struct {
	allow bool
	until time.Time
}

// MaxCached bounds the verdicts a Decider keeps; past it the cache is
// cleared.
const MaxCached = 4096

func (d *Decider) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// Allows reports whether subject holds permission in [hall, origin]. A
// read that cannot be completed is false with the error.
func (d *Decider) Allows(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, subject []byte, permission string) (bool, error) {
	k := cacheKey{hall, origin, string(subject), permission}
	now := d.now()
	d.mu.Lock()
	if c, ok := d.cache[k]; ok && now.Before(c.until) {
		d.mu.Unlock()
		return c.allow, nil
	}
	d.mu.Unlock()
	dec, err := decide(ctx, d.Reader, hall, origin, subject, permission, d.Strict)
	if err != nil {
		return false, err
	}
	hold := d.DenyFor
	if hold == 0 {
		hold = DefaultDenyFor
	}
	if dec.allow {
		if hold = d.AllowFor; hold == 0 {
			hold = DefaultAllowFor
		}
	}
	d.mu.Lock()
	if d.cache == nil || len(d.cache) >= MaxCached {
		d.cache = map[cacheKey]cached{}
	}
	d.cache[k] = cached{allow: dec.allow, until: now.Add(hold)}
	d.mu.Unlock()
	return dec.allow, nil
}

// Forget drops every reused verdict.
func (d *Decider) Forget() {
	d.mu.Lock()
	d.cache = nil
	d.mu.Unlock()
}
