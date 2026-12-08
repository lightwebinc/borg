package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"

	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/bcommon/contextkey"
)

// memberKey is the key this home joins one organization under: the
// context key borg/member/<the organization's key, hex> of the home's
// identity (bcommon contextkey). Two organizations see two keys of one
// person that nobody but the person can tie together, and neither sees the
// identity key.
func memberKey(ctx context.Context, e *bwallet.Embedded, org []byte) (*contextkey.Key, error) {
	label, err := contextkey.Label("borg", "member", hex.EncodeToString(org))
	if err != nil {
		return nil, err
	}
	return contextkey.Derive(ctx, e, e.Originator, label)
}

// actor is a key this home can act as a member under.
type actor struct {
	key  []byte
	w    wallet.Interface
	what string
}

// actors are the keys this home may hold a membership of org under: the
// key made for that organization first, then the identity key, which a
// member granted before member keys existed still acts under. An
// organization's own home acts under its identity alone.
func actors(ctx context.Context, e *bwallet.Embedded, org []byte) ([]actor, error) {
	id := e.Signer().Identity.Compressed()
	self := actor{key: id, w: e, what: "this home's identity key"}
	if bytes.Equal(id, org) {
		return []actor{self}, nil
	}
	mk, err := memberKey(ctx, e, org)
	if err != nil {
		return nil, fmt.Errorf("the member key: %w", err)
	}
	return []actor{{key: mk.Public.Compressed(), w: mk.Wallet, what: "this home's key for the organization"}, self}, nil
}

const keyHelp = `usage: borg key [-org KEY]

Print the key this home joins an organization under. It is made for that
organization alone, from this home's identity: the organization and its
hosts see it and not the identity key, and another organization sees
another key. Give it to the organization, which grants it
(borg org add, borg grant issue). Without -org (or config key org), print
the identity key, which this home's own organization is.

It reads the home and asks nobody.`

func cmdKey(ctx context.Context, g *global, args []string) error {
	fs := g.flagSet("key", keyHelp)
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usage("key takes no arguments")
	}
	e, err := g.openWallet()
	if err != nil {
		return err
	}
	if g.cfg.Org == "" {
		_, _ = fmt.Fprintf(g.stdout, "identity    %s\n", e.Signer().IdentityHex())
		return nil
	}
	org, _, err := parseKey("org", g.cfg.Org)
	if err != nil {
		return err
	}
	if bytes.Equal(org, e.Signer().Identity.Compressed()) {
		return usage("-org is this home's own identity key: an organization does not join itself")
	}
	mk, err := memberKey(ctx, e, org)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(g.stdout, "org         %s\nmember key  %s\n", hex.EncodeToString(org), mk.Hex())
	return nil
}
