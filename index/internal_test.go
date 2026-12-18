package index

import (
	"context"
	"testing"
	"time"
)

// lockProbe is a header source that reads the index while it answers: it
// deadlocks if the index asks it under its lock.
type lockProbe struct {
	ix    *Index
	calls int
}

func (p *lockProbe) CurrentHeight(context.Context) (uint32, error) {
	p.calls++
	p.ix.mu.Lock()
	defer p.ix.mu.Unlock()
	return 200, nil
}

func TestHeadersAskedOutsideTheLock(t *testing.T) {
	p := &lockProbe{}
	ix := New(Options{Headers: p})
	p.ix = ix
	done := make(chan struct{})
	go func() {
		ctx := context.Background()
		ix.View(ctx, Org{Hall: "h_x"})
		ix.Prune(ctx)
		ix.Origins(ctx, "h_x", nil)
		ix.Lacking(ctx, Org{Hall: "h_x"}, false)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the header source was asked under the index's lock")
	}
	if p.calls != 4 {
		t.Fatalf("%d calls: once per request", p.calls)
	}
}

func TestViewsOfUnknownOrgsNotCached(t *testing.T) {
	ix := New(Options{})
	for i := 0; i < 100; i++ {
		var k Org
		k.Hall = "h_x"
		k.Origin[0] = byte(i)
		ix.View(context.Background(), k)
	}
	if len(ix.views) != 0 {
		t.Fatalf("%d views cached of organizations the index does not hold", len(ix.views))
	}
}
