package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lightwebinc/bcommon/principal"
	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/reader"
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

// TestIndexWaitsForHosts (D11 as the lab runs it): the wallet's fee coins
// reach the node late, every token waits in the mempool for its block,
// and the hosts take a token only once it is submitted mined. The index
// verbs resend what the spine holds unsent first, so:
//   - the mint's tree and token, "missing inputs", are sent again as
//     built: no step mints again or pays another coin;
//   - a step that reads the organization before its token's block exits 3
//     (waiting), not 1;
//   - the token that waited is sent to the hosts after its block, so a
//     second device on the root's wallet joins the organization rather
//     than mint its own, and the root admits a paired device.
func TestIndexWaitsForHosts(t *testing.T) {
	r := newRig(t)
	r.x.hold, r.x.late = true, true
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
	fees := func() int {
		r.x.mu.Lock()
		defer r.x.mu.Unlock()
		return r.x.fees
	}

	a.run(exitIncomplete, "not yet with the hosts", "index", "step")
	a.check(t, func(x *indexEnv, g *global) {
		// a real error keeps its own code while a token waits; a read
		// before the block is the wait
		boom := errors.New("boom")
		if err := x.done(g, boom, nil); err != boom {
			t.Fatalf("a real error while a token waits: %v", err)
		}
		var ee *exitError
		if err := x.done(g, fmt.Errorf("read: %w", reader.ErrNoOrg), nil); !errors.As(err, &ee) || ee.code != exitIncomplete {
			t.Fatalf("a read before the block: %v, want exit 3", err)
		}
		// the reader with no answer yet (a spend the node still holds) is
		// the wait too; a rollback is not, and keeps its code (1)
		notYet := fmt.Errorf("%w: the walk has no answer past a token: %w", reader.ErrUnverified, reader.ErrNotYet)
		if err := x.done(g, notYet, nil); !errors.As(err, &ee) || ee.code != exitIncomplete {
			t.Fatalf("a read with no answer yet: %v, want exit 3", err)
		}
		if err := x.done(g, reader.ErrRollback, nil); err != reader.ErrRollback || code(g, err) != exitRefused {
			t.Fatalf("a rollback while a token waits: %v", err)
		}
	})
	paid := fees()
	// again before the coins are there: the tree is sent again, "missing
	// inputs" still
	a.run(exitIncomplete, "Missing inputs", "index", "step")
	r.x.see()
	// the tree and the token go now, as built; the token waits for its block
	a.run(exitIncomplete, "not yet with the hosts", "index", "step")
	if n := fees(); n != paid {
		t.Fatalf("the steps after the mint paid %d more fee coins", n-paid)
	}
	r.x.mine()
	o := a.run(0, "position  0", "index", "show")
	code := regexp.MustCompile(`code      (\S+ \S+)`).FindStringSubmatch(o)
	if code == nil {
		t.Fatalf("no code: %s", o)
	}

	// b joins a's organization: the root's admit token waits for its block
	b.run(exitIncomplete, code[1], "index", "show")
	r.x.mine()
	b.run(0, "position  ", "index", "show")

	out := c.run(0, "borg index admit", "index", "pair", code[1])
	ck := regexp.MustCompile(`device ([0-9a-f]{66})`).FindStringSubmatch(out)
	if ck == nil {
		t.Fatalf("no device key: %s", out)
	}
	a.run(exitIncomplete, "admitted", "index", "admit", ck[1])
	r.x.mine()
	a.run(0, "confirmed", "index", "confirm")
	c.run(0, "position  ", "index", "show")
	// the device keys a rebuild needs are read back as principal keeps
	// them: stored (a, b) and derived again (c, paired)
	for _, d := range []*device{a, b, c} {
		d.check(t, func(x *indexEnv, _ *global) {
			want := ck[1] // c's, as pair printed it: a paired device has none before a step
			if d != c {
				want = fmt.Sprintf("%x", x.p.Device().Compressed())
			}
			k, err := storedDevice(ctx, x.e, d.appHome, principal.DefaultName)
			if err != nil || k == nil || fmt.Sprintf("%x", k.PubKey().Compressed()) != want {
				t.Fatalf("%s: stored device key %v %v, want %s", d.appHome, k, err, want)
			}
		})
	}
}

// check opens d's index as a verb does and runs f on it.
func (d *device) check(t *testing.T, f func(*indexEnv, *global)) {
	t.Helper()
	var ob, eb strings.Builder
	g := &global{stdout: &ob, stderr: &eb, getenv: func(string) string { return "" }, set: map[string]bool{}}
	fs := flag.NewFlagSet("borg", flag.ContinueOnError)
	g.flags.bind(fs)
	if err := fs.Parse([]string{"-home", d.home, "-wallet", d.wallet}); err != nil {
		t.Fatal(err)
	}
	fs.Visit(func(f *flag.Flag) { g.set[f.Name] = true })
	x, err := openIndex(context.Background(), g, d.appHome, principal.DefaultName)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	f(x, g)
}

func TestIndexNeedsAppHome(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	r.want(exitUsage, "-app-home is required", "index", "show")
}
