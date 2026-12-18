package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
)

// publishPolicy publishes p by the root and puts it on the policy set.
func (o *op) publishPolicy(ctx context.Context, p *borgrec.Policy) error {
	p.Head = borgrec.Head{Hall: o.hall, Origin: o.origin, Issuer: o.e.root.Pub()}
	p.Created = uint64(o.e.now().Unix()) //nolint:gosec // a time after 1970
	if err := p.Validate(); err != nil {
		return refused("%v", err)
	}
	rec, err := p.Encode()
	if err != nil {
		return err
	}
	cr, err := o.publish(ctx, rec)
	if err != nil {
		return err
	}
	k, ent, ok := cr.Entry()
	if !ok || k != borgrec.SetPolicy {
		return errors.New("the policy carrier commits to no policy entry")
	}
	o.lists.Put(borgrec.SetPolicy, ent)
	o.notes = append(o.notes, fmt.Sprintf("policy   %x kind %d role %s", cr.Commitment, p.Kind, p.Role))
	return nil
}

func sortedPerms(ps []string) ([]string, error) {
	out := append([]string(nil), ps...)
	sort.Strings(out)
	for _, p := range out {
		if _, err := borgrec.ParsePermission(p); err != nil {
			return nil, usage("permission %q: %v", p, err)
		}
	}
	return out, nil
}

// cmdRoleDefine defines a role and its permissions (policy kind 0).
func cmdRoleDefine(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "role define")
	var perms strs
	fs.Var(&perms, "permission", "a permission the role carries (repeat)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || len(perms) == 0 {
		return usage("role define <role> -permission P...")
	}
	ps, err := sortedPerms(perms)
	if err != nil {
		return err
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		if err := o.publishPolicy(ctx, &borgrec.Policy{Kind: borgrec.KindDefinition, Role: pos[0], Permissions: ps}); err != nil {
			return nil, nil, nil, err
		}
		return o.next(ctx)
	})
}

// parseOrgRef reads HALL:ORIGIN[:GROUP], each in hex but the hall.
func parseOrgRef(s string) (*borgrec.OrgRef, error) {
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return nil, usage("org %q: want HALL:ORIGIN[:GROUP]", s)
	}
	r := &borgrec.OrgRef{Hall: parts[0]}
	if err := borgrec.CheckHall(r.Hall); err != nil {
		return nil, usage("org %q: %v", s, err)
	}
	b, err := hex.DecodeString(parts[1])
	if err != nil || len(b) != borgrec.OriginLen {
		return nil, usage("org %q: the origin is 72 hex digits", s)
	}
	copy(r.Origin[:], b)
	if len(parts) == 3 {
		gb, err := hex.DecodeString(parts[2])
		if err != nil || len(gb) != borgrec.GroupIDLen {
			return nil, usage("org %q: the group is 32 hex digits", s)
		}
		var gid [borgrec.GroupIDLen]byte
		copy(gid[:], gb)
		r.Group = &gid
	}
	return r, nil
}

// cmdBind binds a role (D9): to a key or a group of this organization
// (kind 1, -to), or to the members of another organization, perhaps of
// another hall (kind 2, -to-org HALL:ORIGIN[:GROUP]).
func cmdBind(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "bind")
	to := fs.String("to", "", "a key (66 hex digits), or a group of this organization (id or name)")
	toOrg := fs.String("to-org", "", "another organization: HALL:ORIGIN[:GROUP]")
	exp := fs.Duration("expiry", 0, "how long the binding runs; default without end")
	var perms strs
	fs.Var(&perms, "permission", "an attenuation: only these of the role's permissions (repeat)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || (*to == "") == (*toOrg == "") || *exp < 0 {
		return usage("bind <role> (-to KEY|GROUP | -to-org HALL:ORIGIN[:GROUP]) [-expiry DUR] [-permission P]...")
	}
	ps, err := sortedPerms(perms)
	if err != nil {
		return err
	}
	var ref *borgrec.OrgRef
	if *toOrg != "" {
		if ref, err = parseOrgRef(*toOrg); err != nil {
			return err
		}
	}
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		p := &borgrec.Policy{Kind: borgrec.KindBinding, Role: pos[0], Permissions: ps}
		if *exp > 0 {
			p.Expiry = o.e.now().UTC().Add(*exp).Format(borgrec.ExpiryLayout)
		}
		switch {
		case ref != nil:
			p.Kind, p.ToOrg = borgrec.KindOrgBinding, ref
		case len(*to) == 66:
			k, err := parseKey(*to)
			if err != nil {
				return nil, nil, nil, err
			}
			p.To = k
		default:
			id, _, err := o.findGroup(ctx, *to)
			if err != nil {
				return nil, nil, nil, err
			}
			p.To = id[:]
		}
		if err := o.publishPolicy(ctx, p); err != nil {
			return nil, nil, nil, err
		}
		return o.next(ctx)
	})
}

// cmdPolicyList lists the policy set as the reader verifies it.
func cmdPolicyList(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "policy list")
	if _, err := parseFlags(fs, args); err != nil {
		return err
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
	origin, err := e.origin(ctx, hall)
	if err != nil {
		return err
	}
	org, err := readOrg(ctx, e, hall, origin)
	if err != nil {
		return err
	}
	ps, err := org.Policy(ctx)
	if err != nil {
		return incomplete("policy: %v", err)
	}
	for _, p := range ps {
		if p.Record == nil {
			g.out("%x no carrier", p.Entry.Commitment)
			continue
		}
		r := p.Record
		to := hex.EncodeToString(r.To)
		if r.ToOrg != nil {
			to = fmt.Sprintf("%s:%x", r.ToOrg.Hall, r.ToOrg.Origin)
			if r.ToOrg.Group != nil {
				to += fmt.Sprintf(":%x", *r.ToOrg.Group)
			}
		}
		g.out("%x kind %d role %s to %s permissions %s expiry %s", p.Entry.Commitment, r.Kind, r.Role, to, strings.Join(r.Permissions, ","), r.Expiry)
	}
	return nil
}

// cmdUnbind takes a policy record off the set by its commitment.
func cmdUnbind(ctx context.Context, g *global, args []string) error {
	fs := newFlags(g, "unbind")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("unbind <commitment>")
	}
	b, err := hex.DecodeString(pos[0])
	if err != nil || len(b) != 32 {
		return usage("commitment %q: 64 hex digits, as policy list prints it", pos[0])
	}
	var want [32]byte
	copy(want[:], b)
	return change(ctx, g, func(ctx context.Context, o *op) (*borgrec.Org, *transaction.Transaction, *transaction.Transaction, error) {
		for _, en := range o.org.Sets.State[borgrec.SetPolicy].Entries() {
			if en.Commitment == want {
				o.lists.Drop(borgrec.SetPolicy, en)
				o.notes = append(o.notes, fmt.Sprintf("unbind   %x", en.Commitment))
				return o.next(ctx)
			}
		}
		return nil, nil, nil, refused("no policy record %s", pos[0])
	})
}
