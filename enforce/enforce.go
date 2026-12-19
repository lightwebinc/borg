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
	"errors"
	"time"

	"github.com/bsv-blockchain/go-sdk/wallet"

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
	// Wallet signs every receipt (borgrec.SignReceipt) under the
	// service's identity key; Originator is passed to it. Required.
	Wallet     wallet.Interface
	Originator string
	// Now is the receipt's clock; nil is time.Now.
	Now func() time.Time
}

// Verdict is one decision and its signed receipt: Record is the receipt's
// bytes (spec 17.1) and Signature the service's signature over them, which
// anyone checks with borgrec.VerifyReceipt. Receipt is Record decoded.
type Verdict struct {
	Allow     bool
	Reason    string
	Receipt   borgrec.Receipt
	Record    []byte
	Signature []byte
}

// ErrNoWallet is an Enforcer without a wallet to sign its receipts.
var ErrNoWallet = errors.New("enforce: no wallet to sign receipts")

// Allow decides whether subject holds permission, asked in full (a
// wildcard is refused). The verdict is returned with its signed receipt;
// the error says why a read could not be completed, and the verdict is
// then a deny. A verdict whose receipt cannot be signed is a deny with the
// error, and carries no record.
func (e *Enforcer) Allow(ctx context.Context, subject []byte, permission string) (*Verdict, error) {
	d, err := decide(ctx, e.Reader, e.Hall, e.Origin, subject, permission, e.Strict)
	now := time.Now
	if e.Now != nil {
		now = e.Now
	}
	rc := borgrec.Receipt{
		Hall: e.Hall, Origin: e.Origin, Subject: append([]byte(nil), subject...), Permission: permission,
		Allow: d.allow, Reason: d.reason, Status: borgrec.StatusUnverified, Time: uint64(now().Unix()),
	}
	if o := d.org; o != nil {
		rc.HeaderHeight = uint64(o.TipHeight)
		if o.Walk != nil && o.Status != borgrec.StatusUnverified {
			rc.Status = o.Status
			var h uint32
			rc.Root, h = o.Root()
			rc.RootHeight = uint64(h)
			rc.Tip = o.Walk.Tip
		}
	}
	v := &Verdict{Allow: d.allow, Reason: d.reason, Receipt: rc}
	if e.Wallet == nil {
		return deny(v), errors.Join(err, ErrNoWallet)
	}
	id, werr := e.Wallet.GetPublicKey(ctx, wallet.GetPublicKeyArgs{IdentityKey: true}, e.Originator)
	if werr != nil {
		return deny(v), errors.Join(err, werr)
	}
	v.Receipt.By = id.PublicKey.Compressed()
	rec, sig, serr := borgrec.SignReceipt(ctx, e.Wallet, e.Originator, &v.Receipt)
	if serr != nil {
		return deny(v), errors.Join(err, serr)
	}
	v.Record, v.Signature = rec, sig
	return v, err
}

func deny(v *Verdict) *Verdict {
	v.Allow, v.Reason = false, ReasonUnsigned
	v.Receipt.Allow, v.Receipt.Reason = false, ReasonUnsigned
	return v
}
