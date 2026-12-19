package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"

	"github.com/lightwebinc/bcommon/contextkey"
	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/principal"

	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/principalchain"
	"github.com/lightwebinc/borg/reader"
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
	// the keys a rebuild needs are held before the first resend, which
	// comes before anything that would hold them (Mint, Admit, Commit)
	dev, err := storedDevice(ctx, e, appHome, name)
	if err == nil {
		err = x.c.Hold(x.p.Root, dev)
	}
	if err != nil {
		g.say("borg: keys for a rebuild: %v", err)
	}
	return x, nil
}

// storedDevice is the device key principal keeps in the application home:
// the key it stores for a device on the root's wallet, or the member key
// of a paired device, derived again from the root key it kept. nil before
// principal has one. bcommon principal has no accessor for it, so this
// reads its state file (borg-principal-<name>.json) as principal writes
// it.
func storedDevice(ctx context.Context, e *env, appHome, name string) (*ec.PrivateKey, error) {
	b, err := os.ReadFile(filepath.Join(appHome, "borg-principal-"+name+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s struct {
		Device string `json:"device"`
		Paired bool   `json:"paired"`
		Root   string `json:"root"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	if s.Device != "" {
		raw, err := hex.DecodeString(s.Device)
		if err != nil || len(raw) != 32 {
			return nil, errors.New("the stored device key is not one")
		}
		k, _ := ec.PrivateKeyFromBytes(raw)
		return k, nil
	}
	if !s.Paired || s.Root == "" {
		return nil, nil
	}
	raw, err := hex.DecodeString(s.Root)
	if err != nil {
		return nil, err
	}
	root, err := ec.PublicKeyFromBytes(raw)
	if err != nil {
		return nil, err
	}
	l, err := contextkey.BorgMember(root)
	if err != nil {
		return nil, err
	}
	k, err := contextkey.Derive(ctx, e.w, Originator, l)
	if err != nil {
		return nil, err
	}
	return k.Private, nil
}

// resend sends what the spine journal holds unsent and runs its
// confirmation pass, as borg confirm does for a home: a tree the node had
// not taken (its fee coin not there yet) goes again, as built, and a token
// that waited for its block goes to the hosts. The index verbs are the
// spine's only driver, so each one does this first; without it a waiting
// token never reaches the hosts, and a device that asks them finds no
// organization. It returns how many it confirmed mined and what did not
// go (passing: the verb goes on).
func (x *indexEnv) resend(ctx context.Context) (int, error) {
	rerr := x.c.Resend(ctx)
	n, cerr := x.c.Confirm(ctx)
	return n, errors.Join(rerr, cerr)
}

// done is a verb's answer. While the spine holds a token the hosts have
// not taken (unsent, or waiting for its block), they read the
// organization as it was before it. A verb that left one waiting, or
// failed only on that view (a read right after a mint finds no
// organization yet; ErrWaiting), is incomplete (exit 3), to run again
// after the next block. Any other error keeps its own exit code, and the
// waiting token is noted. note is resend's answer, the reason a token
// still waits. With nothing waiting, err keeps its own code too, and a
// read with no answer yet (reader.ErrNotYet) is exit 3 by readExit.
func (x *indexEnv) done(g *global, err, note error) error {
	w := x.c.Waiting()
	if len(w) == 0 {
		if note != nil {
			g.say("borg: resend: %v", note)
		}
		return err
	}
	msg := fmt.Sprintf("%d token(s) of the index not yet with the hosts (unsent, or waiting for a block): run borg index step after the next block", len(w))
	if err != nil && !waiting(err) {
		if note != nil {
			msg += ": " + note.Error()
		}
		g.say("borg: %s", msg)
		return err
	}
	for _, e := range []error{err, note} {
		if e != nil {
			msg += ": " + e.Error()
		}
	}
	return incomplete("%s", msg)
}

// waiting says err is what a read or a build answers while a token waits:
// the hosts do not hold it yet, or the reader has no answer yet.
func waiting(err error) bool {
	for _, w := range []error{principalchain.ErrWaiting, principalchain.ErrNoState, engine2.ErrUnsent, engine2.ErrPending, reader.ErrNoOrg, reader.ErrNotYet} {
		if errors.Is(err, w) {
			return true
		}
	}
	return false
}

// cmdIndexConfirm resends what the spine holds unsent and confirms what
// was sent, as borg confirm for a home.
func cmdIndexConfirm(ctx context.Context, g *global, args []string) error {
	fs, home, name := indexFlags(g, "index confirm")
	if err := positional(fs, args, 0); err != nil {
		return err
	}
	x, err := openIndex(ctx, g, *home, *name)
	if err != nil {
		return err
	}
	defer x.close()
	n, note := x.resend(ctx)
	_, _ = fmt.Fprintf(x.e.stdout, "confirmed %d\n", n)
	return x.done(g, nil, note)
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
	_, note := x.resend(ctx)
	if err := x.p.Step(ctx); err != nil || !show {
		return x.done(g, err, note)
	}
	return x.done(g, x.print(ctx), note)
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
	_, note := x.resend(ctx)
	if err := x.p.Step(ctx); err != nil {
		return x.done(g, err, note)
	}
	if d := x.p.Device(); d != nil {
		_, _ = fmt.Fprintf(x.e.stdout, "device %x: on the root's device run borg index admit %x\n", d.Compressed(), d.Compressed())
	}
	return x.done(g, nil, note)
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
	_, note := x.resend(ctx)
	if err := x.p.Step(ctx); err != nil {
		return x.done(g, err, note)
	}
	hall, o, ok := x.p.Organization()
	if !ok {
		return incomplete("no organization yet: run borg index step after the next block")
	}
	if err := x.c.Admit(ctx, hall, o, x.p.Root, d); err != nil {
		return x.done(g, err, note)
	}
	_, _ = fmt.Fprintf(x.e.stdout, "admitted %x\n", raw)
	return x.done(g, nil, note)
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
