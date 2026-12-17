// Package enforce decides, on a service's behalf, whether a subject holds a
// permission in an organization of the version 2 contract, and says what
// the decision rested on (docs/spec.md sections 7.3 and 13.4).
//
// Enforcer answers for one organization, the governor a service's unit
// names, and returns a Receipt with every verdict: the latest root token
// and its height, so a service that must not act on state a recovery could
// undo can wait for the age it needs. Decider answers for any organization
// and keeps no receipt.
//
// Both fail closed. An unverified read, a rollback, an unresolved policy
// set and a malformed ask each deny with a reason. A halted chain is read
// as its state after the tip unless Strict, which also denies while the tip's
// token output has an unmined spend: for a service that moves value or
// releases a key.
package enforce

import (
	"context"
	"time"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/reader"
)

// Enforcer decides for one organization. Make one per governor and keep it.
type Enforcer struct {
	Reader *reader.Reader
	Hall   string
	Origin [borgrec.OriginLen]byte
	// Strict denies while the chain is halted or its tip's token output
	// has an unmined spend.
	Strict bool
	// Now is the receipt's clock; nil is time.Now.
	Now func() time.Time
}

// Receipt is what one verdict rested on. A service keeps it with what it
// decided.
type Receipt struct {
	Hall       string
	Origin     [borgrec.OriginLen]byte
	Subject    []byte
	Permission string
	Allow      bool
	Reason     string
	// Status is the chain's status at the read: live, halted or unverified.
	Status string
	// Root and RootHeight are the latest root token and its height: the
	// verdict is as final as that token is old. Zero when unverified.
	Root       [32]byte
	RootHeight uint32
	// Tip is the canonical tip the state was folded from; HeaderHeight the
	// reader's header tip at the read.
	Tip          [32]byte
	HeaderHeight uint32
	// Time is the service's clock at the verdict.
	Time time.Time
}

// Verdict is one decision and its receipt.
type Verdict struct {
	Allow   bool
	Reason  string
	Receipt Receipt
}

// Allow decides whether subject holds permission, asked in full (a
// wildcard is refused). The verdict is always returned, with its receipt;
// the error says why a read could not be completed, and the verdict is
// then a deny.
func (e *Enforcer) Allow(ctx context.Context, subject []byte, permission string) (*Verdict, error) {
	d, err := decide(ctx, e.Reader, e.Hall, e.Origin, subject, permission, e.Strict)
	now := time.Now
	if e.Now != nil {
		now = e.Now
	}
	rc := Receipt{
		Hall: e.Hall, Origin: e.Origin, Subject: append([]byte(nil), subject...), Permission: permission,
		Allow: d.allow, Reason: d.reason, Status: borgrec.StatusUnverified, Time: now().UTC(),
	}
	if o := d.org; o != nil {
		rc.HeaderHeight = o.TipHeight
		if o.Walk != nil && o.Status != borgrec.StatusUnverified {
			rc.Status = o.Status
			rc.Root, rc.RootHeight = o.Root()
			rc.Tip = o.Walk.Tip
		}
	}
	return &Verdict{Allow: d.allow, Reason: d.reason, Receipt: rc}, err
}
