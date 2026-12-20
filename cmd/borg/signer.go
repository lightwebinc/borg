package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/reader"
)

// The signer verbs run on a device's own home and wallet: the device is a
// signer of the organization (device pair), not its root, and acts within
// its permissions (spec 6.3).

const haltWord = "HALT"

// cmdOrgUse points this home at an organization another home made, by its
// origin: a device's home, to act as a signer; or a root's home, to follow
// one discovery did not record (-yes for one rooted at this wallet's key
// that it did not make).
func cmdOrgUse(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org use")
	yes := fs.Bool("yes", false, "follow an organization rooted at this wallet's key that another key made, or whose maker the read does not show")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("org use [-yes] <origin>")
	}
	raw, err := hex.DecodeString(pos[0])
	if err != nil || len(raw) != borgrec.OriginLen {
		return usage("origin %q: want %d hex bytes", pos[0], borgrec.OriginLen)
	}
	e, err := g.open(ctx)
	if err != nil {
		return err
	}
	defer e.close()
	hall, err := e.hall()
	if err != nil {
		return err
	}
	if cur, ok := e.s.Orgs[hall]; ok && cur != pos[0] {
		// re-pointing is refused only from an organization that reads: one
		// that never did (a typo, one not seen yet) is replaced
		if c, err := hex.DecodeString(cur); err == nil && len(c) == borgrec.OriginLen {
			if _, err := readOrg(ctx, e, hall, [borgrec.OriginLen]byte(c)); err == nil {
				return refused("this home already uses %s in %s", cur, hall)
			}
		}
	}
	o := [borgrec.OriginLen]byte(raw)
	// kept only once it reads: a wrong origin is never stored
	org, err := readOrg(ctx, e, hall, o)
	if err != nil {
		return err
	}
	// An organization rooted at this wallet's key that it did not make
	// (a handover or a recovery to the key, which needs no consent from
	// it: spec 8) is followed only on -yes. A device's home follows an
	// organization another key made by design, so the gate is on the root.
	c, made := creatorOf(org)
	if made {
		made = bytes.Equal(c, e.root.Pub())
	}
	maker := "maker not shown"
	if c != nil {
		maker = fmt.Sprintf("made by key %x", c)
	}
	if !made && rootedAt(org, e.root.Pub()) && !*yes {
		return refused("%s is rooted at this wallet's key but this wallet did not make it (%s): whoever holds its recovery key can recover it away from this home. Check, then give -yes to follow it", pos[0], maker)
	}
	if err := e.keep(hall, o); err != nil {
		return err
	}
	if bytes.Equal(org.Walk.TipOrg.Org, e.root.Pub()) {
		_, _ = fmt.Fprintf(e.stdout, "using %s as its root, key %x\n", pos[0], e.root.Pub())
	} else if p := engine2.Position(org.Walk.TipOrg.Signers, e.root.Pub()); p == 0 {
		_, _ = fmt.Fprintf(e.stdout, "using %s; this wallet's key %x is not a signer yet\n", pos[0], e.root.Pub())
	} else {
		_, _ = fmt.Fprintf(e.stdout, "using %s as signer %d, key %x\n", pos[0], p, e.root.Pub())
	}
	// After the using line, which stays the first line and names this
	// wallet's key.
	if !made {
		_, _ = fmt.Fprintf(e.stdout, "note: %s was not made by this wallet (%s)\n", pos[0], maker)
	}
	return nil
}

// beginSigner reads the organization for a signer: this wallet's key must
// be one of the tip's signers.
func beginSigner(ctx context.Context, e *env) (*op, uint64, error) {
	hall, err := e.hall()
	if err != nil {
		return nil, 0, err
	}
	origin, err := e.origin(ctx, hall)
	if err != nil {
		return nil, 0, err
	}
	org, err := readOrg(ctx, e, hall, origin)
	if err != nil {
		return nil, 0, err
	}
	if org.Status == borgrec.StatusHalted {
		return nil, 0, refused("the organization is halted already: only the root resumes it (borg org resume)")
	}
	if org.Pending {
		return nil, 0, incomplete("a token of the organization is not yet mined: wait for its block, run borg confirm, then again")
	}
	p := engine2.Position(org.Walk.TipOrg.Signers, e.root.Pub())
	if p == 0 {
		return nil, 0, refused("this wallet's key %x is not a signer of the organization", e.root.Pub())
	}
	return &op{e: e, hall: hall, origin: origin, org: org}, p, nil
}

// cmdOrgHalt spends the tip's token output to something that is no token
// (spec 6.3): every other signer stops until the root resumes. With a
// quorum above 1 one signer cannot halt.
func cmdOrgHalt(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org halt")
	confirm := fs.String("confirm", "", "the word "+haltWord+": the root alone can resume")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usage("org halt -confirm %s", haltWord)
	}
	if *confirm != haltWord {
		return refused("a halt stops every signer until the root resumes: give -confirm %s", haltWord)
	}
	e, err := g.open(ctx)
	if err != nil {
		return err
	}
	defer e.close()
	o, _, err := beginSigner(ctx, e)
	if err != nil {
		return err
	}
	if q := o.org.Walk.TipOrg.Quorum; q != 1 {
		return refused("the quorum is %d: one signer cannot halt the chain", q)
	}
	tip, err := o.tx(ctx, o.org.Walk.Tip)
	if err != nil {
		return err
	}
	tx, err := e.e.Halt(ctx, tip, o.org.Walk.TipOrg, e.root)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.stdout, "halt     %s on %s\nthe root resumes with borg org resume [-drop-signer KEY]\n", tx.TxID(), tip.TxID())
	return nil
}

// cmdOrgStep is a signer's step: it drops signers (borg/drop/signer),
// itself included, as when a device is stolen.
func cmdOrgStep(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "org step")
	var drops strs
	fs.Var(&drops, "drop-signer", "a signer to drop (repeatable)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 || len(drops) == 0 {
		return usage("org step -drop-signer KEY...")
	}
	var keys [][]byte
	for _, d := range drops {
		k, err := parseKey(d)
		if err != nil {
			return err
		}
		keys = append(keys, k)
	}
	e, err := g.open(ctx)
	if err != nil {
		return err
	}
	defer e.close()
	o, me, err := beginSigner(ctx, e)
	if err != nil {
		return err
	}
	parent := o.org.Walk.TipOrg
	if parent.Quorum != 1 {
		return refused("the quorum is %d: this home signs alone", parent.Quorum)
	}
	tip, err := o.tx(ctx, o.org.Walk.Tip)
	if err != nil {
		return err
	}
	rec := engine2.NextStep(tip, parent, me)
	for _, k := range keys {
		if engine2.Position(rec.Signers, k) == 0 {
			return refused("%x is not a signer", k)
		}
		var keep []borgrec.Signer
		for _, s := range rec.Signers {
			if !bytes.Equal(s.Key, k) {
				keep = append(keep, s)
			}
		}
		rec.Signers = keep
	}
	if len(rec.Signers) == 0 {
		rec.Quorum = 0
	}
	if _, err := (engine2.Lists{}).Apply(rec, o.org.Sets.State); err != nil {
		return err
	}
	tx, err := e.e.Step(ctx, tip, parent, rec, e.root)
	if err != nil {
		return refused("%v", err)
	}
	wait, err := sentToken(e.e.SendToken(ctx, o.hall, o.origin, tx, tip))
	if err != nil {
		return err
	}
	for _, k := range keys {
		_, _ = fmt.Fprintf(e.stdout, "dropped  %x (the root rotates its groups: borg group rotate)\n", k)
	}
	_, _ = fmt.Fprintf(e.stdout, "token    %s (seq %d)\n", tx.TxID(), rec.Seq)
	if wait {
		return incomplete(unmined)
	}
	return nil
}

// creatorOf is reader.Org.Creator; tests replace it to read an
// organization whose path lacks the seq 0 token.
var creatorOf = (*reader.Org).Creator

// rootedAt says the organization's canonical spine has had key as a root
// key: what the hosts' origins class lists under it.
func rootedAt(org *reader.Org, key []byte) bool {
	for _, r := range org.Roots() {
		if bytes.Equal(r, key) {
			return true
		}
	}
	return false
}
