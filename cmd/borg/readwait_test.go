package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lightwebinc/borg/reader"
)

// TestReadNotYetWaits: a read the reader cannot answer yet (its spend
// source 4 blocks behind: an "unspent" not fresh, as right after a block
// the node has not caught up to) exits 3, a wait, in the org verbs and in
// the index verbs. A source more than reader.NotYetBlocks behind is no
// answer (exit 2): a stale source cannot keep borg waiting. Evidence that refuses (the spend source answering on
// blocks that are not the reader's) is refused, exit 1, never a wait; a
// spend source that does not answer is a transport error, exit 2.
func TestReadNotYetWaits(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(r *rig)
		code int
		sub  string
	}{
		{"not-yet", func(r *rig) { r.x.w.Lag = 4 }, exitIncomplete, "no answer yet"},
		{"stale", func(r *rig) { r.x.w.Lag = reader.NotYetBlocks + 1 }, exitUsage, "behind the header tip"},
		{"fork", func(r *rig) { r.x.w.Fork = true }, exitRefused, "is not the reader's"},
		{"source-down", func(r *rig) { r.x.w.SpendErr = errors.New("down") }, exitUsage, "did not answer"},
	} {
		t.Run("org/"+c.name, func(t *testing.T) {
			r := newRig(t)
			r.must("-hall", testHall, "init")
			r.must("org", "create", "acme")
			r.must("org", "show")
			c.set(r)
			r.want(c.code, c.sub, "org", "show")
			r.want(c.code, c.sub, "group", "list")
		})
		t.Run("index/"+c.name, func(t *testing.T) {
			r := newRig(t)
			d := &device{r: r, home: filepath.Join(t.TempDir(), "a", "borg"), appHome: filepath.Join(t.TempDir(), "a", "app"), wallet: "w:1"}
			var ob, eb strings.Builder
			if code := run(context.Background(), []string{"-home", d.home, "-wallet", d.wallet, "-hall", testHall, "init"}, nil, &ob, &eb, func(string) string { return "" }); code != 0 {
				t.Fatalf("init: %s", eb.String())
			}
			d.run(0, "", "index", "step")
			r.x.blocks(1)
			d.run(0, "position  ", "index", "show")
			c.set(r)
			d.run(c.code, c.sub, "index", "show")
			d.run(c.code, c.sub, "index", "step")
		})
	}
}
