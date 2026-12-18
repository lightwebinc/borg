package enforce_test

import (
	"errors"
	"testing"
	"time"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/enforce"
	"github.com/lightwebinc/borg/internal/readertest"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
)

const write = "bweb/page/write"

// StaleFor keeps an allow through reads that fail, for StaleFor from the
// read that allowed it, and the answer says so (ErrStale). A deny is never
// kept, and zero StaleFor keeps nothing.
func TestDeciderStaleFor(t *testing.T) {
	f, r := fixture(t)
	t0 := now
	d := &enforce.Decider{Reader: r, AllowFor: time.Nanosecond, StaleFor: time.Minute, Now: func() time.Time { return t0 }}
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); !ok || err != nil {
		t.Fatalf("first: %v %v", ok, err)
	}
	f.W.SpendErr = errors.New("down")
	t0 = now.Add(time.Second)
	ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write)
	if !ok || !errors.Is(err, enforce.ErrStale) {
		t.Fatalf("stale: %v %v", ok, err)
	}
	// Bob was never allowed: a failed read denies him.
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Bob.Pub(), "bweb/site/x"); ok || err == nil || errors.Is(err, enforce.ErrStale) {
		t.Fatalf("bob: %v %v", ok, err)
	}
	t0 = now.Add(time.Minute + time.Second)
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || errors.Is(err, enforce.ErrStale) {
		t.Fatalf("past StaleFor: %v %v", ok, err)
	}

	z := &enforce.Decider{Reader: f.W.Reader(), AllowFor: time.Nanosecond, Now: func() time.Time { return t0 }}
	f.W.SpendErr = nil
	if ok, _ := z.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); !ok {
		t.Fatal("zero: first")
	}
	f.W.SpendErr = errors.New("down")
	t0 = t0.Add(time.Second)
	if ok, err := z.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || errors.Is(err, enforce.ErrStale) {
		t.Fatalf("zero StaleFor kept an allow: %v %v", ok, err)
	}
}

// A completed deny ends the allow: a later failed read stands on nothing.
func TestDeciderStaleEndsOnDeny(t *testing.T) {
	f, r := fixture(t)
	t0 := now
	d := &enforce.Decider{Reader: r, AllowFor: time.Nanosecond, DenyFor: time.Nanosecond, StaleFor: time.Hour, Now: func() time.Time { return t0 }}
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); !ok {
		t.Fatal("first")
	}
	f.A.Step(readertest.Dev, nil, []borgrec.Entry{f.E["bind/alice"]})
	t0 = t0.Add(time.Second)
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || err != nil {
		t.Fatalf("unbound: %v %v", ok, err)
	}
	f.W.SpendErr = errors.New("down")
	t0 = t0.Add(time.Second)
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || errors.Is(err, enforce.ErrStale) {
		t.Fatalf("a deny was followed by a stale allow: %v %v", ok, err)
	}
}

// Once a later tip is verified, by any read of this Decider, an allow
// read at an earlier tip never stands: the later token may revoke it.
func TestDeciderStaleNotPastLaterTip(t *testing.T) {
	f, r := fixture(t)
	t0 := now
	d := &enforce.Decider{Reader: r, AllowFor: time.Nanosecond, DenyFor: time.Nanosecond, StaleFor: time.Hour, Now: func() time.Time { return t0 }}
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); !ok {
		t.Fatal("first")
	}
	f.A.Step(readertest.Dev, nil, []borgrec.Entry{f.E["bind/alice"]})
	t0 = t0.Add(time.Second)
	// Another subject's read verifies the later tip.
	if _, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Bob.Pub(), write); err != nil {
		t.Fatal(err)
	}
	f.W.SpendErr = errors.New("down")
	t0 = t0.Add(time.Second)
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || errors.Is(err, enforce.ErrStale) {
		t.Fatalf("an allow stood past a later tip: %v %v", ok, err)
	}
}

// A read that fails after verifying a walk to a later tip (a root step
// whose policy set is unresolved) ends the allow too.
func TestDeciderStaleFailedReadOfLaterTip(t *testing.T) {
	f, r := fixture(t)
	t0 := now
	d := &enforce.Decider{Reader: r, AllowFor: time.Nanosecond, StaleFor: time.Hour, Now: func() time.Time { return t0 }}
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); !ok {
		t.Fatal("first")
	}
	f.A.RootStepWith(nil, nil, func(o *borgrec.Org) { o.Sets[borgrec.SetPolicy].Count++ })
	t0 = t0.Add(time.Second)
	ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write)
	if ok || errors.Is(err, enforce.ErrStale) || err == nil {
		t.Fatalf("an allow stood past a later tip read unresolved: %v %v", ok, err)
	}
}

// A completed deny at the same tip (alice's grant expired) ends the allow.
func TestDeciderStaleEndsOnDenyAtSameTip(t *testing.T) {
	f, r := fixture(t)
	t0 := now
	r.Now = func() time.Time { return t0 }
	d := &enforce.Decider{Reader: r, AllowFor: time.Nanosecond, DenyFor: time.Nanosecond, StaleFor: 100000 * time.Hour, Now: func() time.Time { return t0 }}
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); !ok {
		t.Fatal("first")
	}
	t0 = time.Date(2031, 2, 1, 0, 0, 0, 0, time.UTC)
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || err != nil {
		t.Fatalf("expired: %v %v", ok, err)
	}
	f.W.SpendErr = errors.New("down")
	t0 = t0.Add(time.Second)
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || errors.Is(err, enforce.ErrStale) {
		t.Fatalf("a deny at the same tip was followed by a stale allow: %v %v", ok, err)
	}
}

// Only a read that could not be completed stands on the last allow: a
// Decider whose reader lost its spend source is not a failed read.
func TestDeciderStaleNotOnNoReader(t *testing.T) {
	f, r := fixture(t)
	t0 := now
	d := &enforce.Decider{Reader: r, AllowFor: time.Nanosecond, StaleFor: time.Hour, Now: func() time.Time { return t0 }}
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); !ok {
		t.Fatal("first")
	}
	r.Spends = nil
	t0 = t0.Add(time.Second)
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || errors.Is(err, enforce.ErrStale) {
		t.Fatalf("no reader: %v %v", ok, err)
	}
}

// A read that completes at an older tip, after a newer tip was verified
// (a lagging host), never puts the older tip back: a subject revoked at
// the newer tip does not stand stale on it.
func TestDeciderStaleNotFromOlderRead(t *testing.T) {
	f, r := fixture(t)
	old, ro := fixture(t)
	if old.A.Origin != f.A.Origin || old.A.Tip() != f.A.Tip() {
		t.Fatal("fixtures differ")
	}
	t0 := now
	d := &enforce.Decider{Reader: r, AllowFor: time.Nanosecond, DenyFor: time.Nanosecond, StaleFor: time.Hour, Now: func() time.Time { return t0 }}
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); !ok {
		t.Fatal("first")
	}
	f.A.Step(readertest.Dev, nil, []borgrec.Entry{f.E["bind/alice"]})
	t0 = t0.Add(time.Second)
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || err != nil {
		t.Fatalf("unbound: %v %v", ok, err)
	}
	d.Reader = ro
	t0 = t0.Add(time.Second)
	if _, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); err != nil {
		t.Fatalf("older read: %v", err)
	}
	old.W.SpendErr = errors.New("down")
	t0 = t0.Add(time.Second)
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), write); ok || errors.Is(err, enforce.ErrStale) {
		t.Fatalf("an older read put back a revoked allow: %v %v", ok, err)
	}
}
