package main

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lightwebinc/bcommon/principal"
	"github.com/lightwebinc/borg/borgrec"
)

// device is one device of the grid: its own borg home and application
// home, and a wallet.
type device struct {
	r       *rig
	home    string
	appHome string
	wallet  string
}

func (d *device) run(code int, sub string, args ...string) string {
	d.r.t.Helper()
	full := append([]string{"-home", d.home, "-wallet", d.wallet}, args...)
	full = append(full, "-app-home", d.appHome)
	var ob, eb strings.Builder
	c := run(context.Background(), full, nil, &ob, &eb, func(string) string { return "" })
	o, e := ob.String(), eb.String()
	if c != code || !strings.Contains(o+e, sub) {
		d.r.t.Fatalf("borg %v: exit %d, want %d with %q\n%s%s", args, c, code, sub, o, e)
	}
	return o
}

// TestIndexGrid (D11): the three-device grid of bcommon principal on
// principalchain. Device a mints, b shares the root's wallet and joins,
// c has its own wallet and pairs; the root admits c. An entry each is
// committed by its own device at the grid point plus its position.
func TestIndexGrid(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	dir := t.TempDir()
	mk := func(name, w string) *device {
		d := &device{r: r, home: filepath.Join(dir, name, "borg"), appHome: filepath.Join(dir, name, "app"), wallet: w}
		var ob, eb strings.Builder
		if c := run(ctx, []string{"-home", d.home, "-wallet", w, "-hall", testHall, "init"}, nil, &ob, &eb, func(string) string { return "" }); c != 0 {
			t.Fatalf("init %s: %s", name, eb.String())
		}
		return d
	}
	a, b, c := mk("a", "w:1"), mk("b", "w:1"), mk("c", "w:2")

	a.run(0, "", "index", "step")
	r.x.blocks(1)
	o := a.run(0, "position  ", "index", "show")
	code := regexp.MustCompile(`code      (\S+ \S+)`).FindStringSubmatch(o)
	if code == nil {
		t.Fatalf("no code: %s", o)
	}
	b.run(0, "", "index", "step")
	r.x.blocks(1)
	b.run(0, "position  ", "index", "show")

	out := c.run(0, "borg index admit", "index", "pair", code[1])
	ck := regexp.MustCompile(`device ([0-9a-f]{66})`).FindStringSubmatch(out)
	if ck == nil {
		t.Fatalf("no device key: %s", out)
	}
	c.run(0, "not a signer", "index", "show")
	a.run(0, "admitted", "index", "admit", ck[1])
	r.x.blocks(1)
	// a device's place is its place among the signers, which are
	// ordered by key: each one commits at the grid point plus it
	at := map[int]*device{}
	for _, d := range []*device{a, b, c} {
		m := regexp.MustCompile(`position  (\d)`).FindStringSubmatch(d.run(0, "position  ", "index", "show"))
		if m == nil {
			t.Fatalf("%s not a signer", d.appHome)
		}
		at[int(m[1][0]-'0')] = d
	}
	if len(at) != 3 {
		t.Fatalf("positions %v, want 0, 1 and 2", at)
	}

	for i, d := range []*device{a, b, c} {
		d.run(0, "queued", "index", "record", "-app", "bweb", "-unit", "site/"+string(rune('a'+i))+".example",
			"-key", key(byte(20+i)), "-label", "bweb/site/"+string(rune('a'+i))+".example")
		d.run(0, "queued    1", "index", "show")
	}
	// up to the grid point: nothing is due before it
	r.x.mu.Lock()
	grid := (r.x.w.Tip/principal.GridBlocks + 1) * principal.GridBlocks
	r.x.mu.Unlock()
	for r.x.tip() < grid {
		r.x.blocks(1)
	}
	for i := range 3 {
		d := at[i]
		// each device commits at the grid point plus its position
		for r.x.tip() < grid+uint32(i) {
			r.x.blocks(1)
		}
		d.run(0, "", "index", "step")
		r.x.blocks(1)
		d.run(0, "queued    0\ncommitted 1", "index", "show")
	}
	hall, origin := strings.Fields(code[1])[0], strings.Fields(code[1])[1]
	or, err := principal.ParseOrigin(origin)
	if err != nil {
		t.Fatal(err)
	}
	org, err := r.x.w.Reader().Read(ctx, hall, [borgrec.OriginLen]byte(or))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(org.Sets.State[borgrec.SetIndex]); n == 0 {
		t.Fatal("no index page on the chain")
	}
}

func TestIndexNeedsAppHome(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	r.want(exitUsage, "-app-home is required", "index", "show")
}
