package main

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"

	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/principal"

	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/principalchain"
)

// The index verbs drive bcommon principal, the organization of one every
// b-app keeps, on its grid: they act on an application home (-app-home), as
// the app would. The device key stays where principal keeps it, in that
// home; borg adds no key of its own.

const (
	spineFile      = "borg-spine.jsonl"
	indexCoinsFile = "fee-coins.jsonl"
)

type indexEnv struct {
	e *env
	c *principalchain.Chain
	p *principal.Principal
}

func (x *indexEnv) close() {
	if x.c != nil {
		_ = x.c.Shut()
	}
	x.e.close()
}

func indexFlags(g *global, name string) (*flag.FlagSet, *string, *string) {
	fs := newFlags(g, name)
	home := fs.String("app-home", "", "the application home principal keeps its state in (required)")
	pname := fs.String("name", principal.DefaultName, "the principal's name")
	return fs, home, pname
}

// openIndex opens the borg home for the backends and the principal of the
// application home on them.
func openIndex(ctx context.Context, g *global, appHome, name string) (*indexEnv, error) {
	if appHome == "" {
		return nil, usage("-app-home is required")
	}
	if err := os.MkdirAll(appHome, 0o700); err != nil {
		return nil, err
	}
	e, err := g.open(ctx)
	if err != nil {
		return nil, err
	}
	x := &indexEnv{e: e}
	f := e.funder
	var wf *WalletFunder
	if w, ok := f.(*WalletFunder); ok {
		// the spine's fees are its own: their coins and their spends are
		// in the application home
		wf = &WalletFunder{W: w.W, Originator: w.Originator, Amount: w.Amount, Min: w.Min,
			Coins: filepath.Join(appHome, indexCoinsFile)}
		f = wf
	}
	x.c, err = principalchain.New(principalchain.Options{Journal: filepath.Join(appHome, spineFile), Funder: f,
		Fees: mint.DefaultFees, Net: e.net, Hosts: e.hosts, Min: e.s.Min, Headers: e.headers, Spends: e.spends,
		Notify: func(n engine2.Notice) {
			if n.Err != nil {
				g.say("borg: %s %s: %v", n.What, n.Txid, n.Err)
			}
		}, Now: e.now})
	if err != nil {
		x.close()
		return nil, err
	}
	if wf != nil {
		wf.Journal = x.c.Journal()
	}
	x.p, err = principal.Ensure(ctx, principal.Options{Wallet: e.w, Originator: Originator, Name: name, Home: appHome,
		Chain: x.c, Notify: func(n principal.Notice) { g.say("borg: %s", n) }})
	if err != nil {
		x.close()
		return nil, err
	}
	return x, nil
}

// cmdIndexStep runs one step: find, mint or join the organization, and
// commit what the grid makes due. "show" is a step that prints the state.
func cmdIndexStep(ctx context.Context, g *global, args []string, show bool) error {
	fs, home, name := indexFlags(g, "index step")
	if err := positional(fs, args, 0); err != nil {
		return err
	}
	x, err := openIndex(ctx, g, *home, *name)
	if err != nil {
		return err
	}
	defer x.close()
	if err := x.p.Step(ctx); err != nil {
		return err
	}
	if !show {
		return nil
	}
	return x.print(ctx)
}

func (x *indexEnv) print(ctx context.Context) error {
	out := x.e.stdout
	_, _ = fmt.Fprintf(out, "hall      %s\n", x.p.Hall)
	_, _ = fmt.Fprintf(out, "root      %x\n", x.p.Root.Public.Compressed())
	if d := x.p.Device(); d != nil {
		_, _ = fmt.Fprintf(out, "device    %x\n", d.Compressed())
	}
	hall, o, ok := x.p.Organization()
	if !ok {
		_, _ = fmt.Fprintln(out, "origin    none yet")
		return nil
	}
	_, _ = fmt.Fprintf(out, "code      %s\n", principal.Code(hall, o))
	if d := x.p.Device(); d != nil {
		pos, signer, err := x.c.Position(ctx, hall, o, d)
		if err != nil {
			return err
		}
		if signer {
			_, _ = fmt.Fprintf(out, "position  %d\n", pos)
		} else {
			_, _ = fmt.Fprintln(out, "position  not a signer: the root admits this device")
		}
	}
	q, err := x.p.Queued()
	if err != nil {
		return err
	}
	c, err := x.p.Committed()
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "queued    %d\ncommitted %d\n", len(q), len(c))
	for _, en := range c {
		_, _ = fmt.Fprintf(out, "  %s %s %x %s\n", en.App, en.Unit, en.Key, en.Label)
	}
	return nil
}

// cmdIndexRecord queues a unit; a step on the grid commits it.
func cmdIndexRecord(ctx context.Context, g *global, args []string) error {
	fs, home, name := indexFlags(g, "index record")
	app := fs.String("app", "", "the app (1 to 16 bytes)")
	unit := fs.String("unit", "", "the unit (1 to 128 bytes)")
	key := fs.String("key", "", "the unit's public key, compressed hex")
	label := fs.String("label", "", "the unit key's label")
	if err := positional(fs, args, 0); err != nil {
		return err
	}
	k, err := hex.DecodeString(*key)
	if err != nil {
		return usage("-key: want compressed hex")
	}
	x, err := openIndex(ctx, g, *home, *name)
	if err != nil {
		return err
	}
	defer x.close()
	en := principal.Entry{App: *app, Unit: *unit, Key: k, Label: *label, Added: uint64(x.e.now().Unix())} //nolint:gosec // a time after 1970
	if err := x.p.Record(en); err != nil {
		return refused("%v", err)
	}
	_, _ = fmt.Fprintln(x.e.stdout, "queued: a step on the grid commits it")
	return nil
}

// cmdIndexPair points an application home at another device's
// organization; the device then shows its key for the root to admit.
func cmdIndexPair(ctx context.Context, g *global, args []string) error {
	fs, home, name := indexFlags(g, "index pair")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("%s: one argument", fs.Name())
	}
	if *home == "" {
		return usage("-app-home is required")
	}
	if err := principal.Pair(*home, *name, pos[0]); err != nil {
		return refused("%v", err)
	}
	x, err := openIndex(ctx, g, *home, *name)
	if err != nil {
		return err
	}
	defer x.close()
	if err := x.p.Step(ctx); err != nil {
		return err
	}
	if d := x.p.Device(); d != nil {
		_, _ = fmt.Fprintf(x.e.stdout, "device %x: on the root's device run borg index admit %x\n", d.Compressed(), d.Compressed())
	}
	return nil
}

// cmdIndexAdmit, on a device of the root, names a paired device a signer
// of the index and puts it in the index group.
func cmdIndexAdmit(ctx context.Context, g *global, args []string) error {
	fs, home, name := indexFlags(g, "index admit")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("%s: one argument", fs.Name())
	}
	raw, err := hex.DecodeString(pos[0])
	if err != nil {
		return usage("device key: want compressed hex")
	}
	d, err := ec.PublicKeyFromBytes(raw)
	if err != nil {
		return usage("device key: %v", err)
	}
	x, err := openIndex(ctx, g, *home, *name)
	if err != nil {
		return err
	}
	defer x.close()
	if err := x.p.Step(ctx); err != nil {
		return err
	}
	hall, o, ok := x.p.Organization()
	if !ok {
		return incomplete("no organization yet: run borg index step after the next block")
	}
	if err := x.c.Admit(ctx, hall, o, x.p.Root, d); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(x.e.stdout, "admitted %x\n", raw)
	return nil
}

func positional(fs *flag.FlagSet, args []string, n int) error {
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != n {
		return usage("%s: %d arguments", fs.Name(), n)
	}
	return nil
}
