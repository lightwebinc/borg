package borgrec

import (
	"bytes"
	"fmt"
	"sort"
	"time"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/record"
)

// Policy record keys, after the head.
const (
	PKKind        = 4
	PKRole        = 5
	PKPermissions = 6
	PKTo          = 7
	PKExpiry      = 8
	PKCreated     = 9
	pkLast        = PKCreated
)

// MaxOrgBindings is the most current bindings to other organizations (kind
// 2) one role may have. A role with more gets nothing from any of them.
const MaxOrgBindings = 8

// OrgRef names another organization, and one of its groups or, with a nil
// Group, all its members: the subject of a kind 2 binding.
type OrgRef struct {
	Hall   string
	Origin [OriginLen]byte
	Group  *[GroupIDLen]byte
}

// Policy is one policy record: a role definition (kind 0), a binding of a
// role to a key or a group of this organization (kind 1), or a binding to
// the members of another organization (kind 2). It is in the clear.
//
// A permission under the service "borg" in a policy record means nothing:
// authority over the chain is the signers' alone and is never read from
// policy (Effective drops such a permission).
type Policy struct {
	Head                 // keys 1 to 3
	Kind        uint64   // key 4
	Role        string   // key 5, the role this record defines or binds
	Permissions []string // key 6, a definition's permissions, or a binding's attenuation
	To          []byte   // key 7 of kind 1: an identity key (33 bytes) or a group identifier (16)
	ToOrg       *OrgRef  // key 7 of kind 2: [hall, origin, group or null]
	Expiry      string   // key 8, a binding's expiry; "" is CBOR null
	Created     uint64   // key 9, Unix seconds, a claim
	Extra       cbor.Map // integer keys above 9, preserved and ignored
}

// IsBinding reports whether the record binds a role rather than defining one.
func (p *Policy) IsBinding() bool { return p.Kind != KindDefinition }

// Qualifier is the qualifier of the entry that commits this record.
func (p *Policy) Qualifier() []byte { return PolicyQualifier(byte(p.Kind), p.Role) }

// Validate applies every rule that needs only the record itself.
func (p *Policy) Validate() error {
	if err := record.CheckExtra(p.Extra, pkLast, pkLast+1); err != nil {
		return err
	}
	if err := p.check(); err != nil {
		return err
	}
	if err := record.InRange(p.Kind, KindDefinition, KindOrgBinding, "kind"); err != nil {
		return err
	}
	if err := CheckRoleName(p.Role); err != nil {
		return err
	}
	if err := checkPermissions(p.Permissions); err != nil {
		return err
	}
	if err := p.checkTo(); err != nil {
		return err
	}
	if p.Expiry != "" {
		if _, err := ParseExpiry(p.Expiry); err != nil {
			return err
		}
	}
	if err := record.InRange(p.Created, 1, MaxTime, "created"); err != nil {
		return err
	}
	return p.cross()
}

// checkPermissions is key 6's rule: at most MaxPermissions members, strictly
// ascending by bytes so one set has one encoding, each one a permission.
func checkPermissions(a []string) error {
	if len(a) > MaxPermissions {
		return fmt.Errorf("%w: permissions", ErrList)
	}
	for i, s := range a {
		if i > 0 && a[i-1] >= s {
			return fmt.Errorf("%w: permissions", ErrList)
		}
		if _, err := ParsePermission(s); err != nil {
			return fmt.Errorf("%w: %q", ErrPermission, s)
		}
	}
	return nil
}

// checkTo is key 7's own rule: a kind 1 subject is a group identifier or an
// identity key that is not the anyone key; a kind 2 subject names a hall.
func (p *Policy) checkTo() error {
	if p.ToOrg != nil {
		return CheckHall(p.ToOrg.Hall)
	}
	switch len(p.To) {
	case 0, GroupIDLen:
		return nil
	case 33:
		if err := CheckIdentity(p.To); err != nil {
			return err
		}
		if IsAnyone(p.To) {
			return fmt.Errorf("%w: a binding to the anyone key", ErrIdentity)
		}
		return nil
	}
	return fmt.Errorf("%w: to is neither a group identifier nor an identity key", ErrIdentity)
}

// cross is the rules across fields: the subject is the one its kind takes,
// and a definition has no expiry.
func (p *Policy) cross() error {
	switch p.Kind {
	case KindDefinition:
		if len(p.To) != 0 || p.ToOrg != nil || p.Expiry != "" {
			return fmt.Errorf("%w: a role definition has no subject and no expiry", ErrBinding)
		}
	case KindBinding:
		if len(p.To) == 0 || p.ToOrg != nil {
			return fmt.Errorf("%w: a binding names a group or a key", ErrBinding)
		}
	case KindOrgBinding:
		if len(p.To) != 0 || p.ToOrg == nil {
			return fmt.Errorf("%w: a binding to an organization names [hall, origin, group]", ErrBinding)
		}
	}
	return nil
}

func nullableText(s string) cbor.Value {
	if s == "" {
		return nil
	}
	return s
}

func (p *Policy) toValue() cbor.Value {
	if r := p.ToOrg; r != nil {
		var g cbor.Value
		if r.Group != nil {
			g = append([]byte(nil), r.Group[:]...)
		}
		return []cbor.Value{r.Hall, append([]byte(nil), r.Origin[:]...), g}
	}
	return nullableBytes(p.To)
}

// Encode writes the policy record in canonical CBOR.
func (p *Policy) Encode() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	perms := make([]cbor.Value, len(p.Permissions))
	for i, s := range p.Permissions {
		perms[i] = s
	}
	m := append(p.pairs(MagicPolicy),
		cbor.Pair{Key: uint64(PKKind), Val: p.Kind},
		cbor.Pair{Key: uint64(PKRole), Val: p.Role},
		cbor.Pair{Key: uint64(PKPermissions), Val: perms},
		cbor.Pair{Key: uint64(PKTo), Val: p.toValue()},
		cbor.Pair{Key: uint64(PKExpiry), Val: nullableText(p.Expiry)},
		cbor.Pair{Key: uint64(PKCreated), Val: p.Created},
	)
	return record.Encode(m, p.Extra, MaxCarrierRecord)
}

func (p *Policy) decodeTo(v cbor.Value) error {
	bad := fmt.Errorf("%w: key %d", ErrType, PKTo)
	switch t := v.(type) {
	case nil:
		return nil
	case []byte:
		p.To = t
		return nil
	case []cbor.Value:
		if len(t) != 3 {
			return bad
		}
		hall, ok1 := t[0].(string)
		origin, ok2 := t[1].([]byte)
		if !ok1 || !ok2 || len(origin) != OriginLen {
			return bad
		}
		r := &OrgRef{Hall: hall, Origin: [OriginLen]byte(origin)}
		switch g := t[2].(type) {
		case nil:
		case []byte:
			if len(g) != GroupIDLen {
				return bad
			}
			id := [GroupIDLen]byte(g)
			r.Group = &id
		default:
			return bad
		}
		p.ToOrg = r
		return nil
	}
	return bad
}

// DecodePolicy parses a policy record in the refusal order.
func DecodePolicy(b []byte) (*Policy, error) {
	f, err := decodeRecord(b, MaxCarrierRecord, pkLast, MagicPolicy)
	if err != nil {
		return nil, err
	}
	p := &Policy{Extra: f.Extra}
	if p.Head, err = f.head(); err != nil {
		return nil, err
	}
	if p.Kind, err = f.Uint(PKKind, KindDefinition, KindOrgBinding); err != nil {
		return nil, err
	}
	if p.Role, err = f.Text(PKRole); err != nil {
		return nil, err
	}
	if err := CheckRoleName(p.Role); err != nil {
		return nil, err
	}
	if p.Permissions, err = f.textList(PKPermissions, MaxPermissions); err != nil {
		return nil, err
	}
	if err := checkPermissions(p.Permissions); err != nil {
		return nil, err
	}
	to, err := f.Need(PKTo)
	if err != nil {
		return nil, err
	}
	if err := p.decodeTo(to); err != nil {
		return nil, err
	}
	if err := p.checkTo(); err != nil {
		return nil, err
	}
	if p.Expiry, err = f.nullableText(PKExpiry); err != nil {
		return nil, err
	}
	if p.Expiry != "" {
		if _, err := ParseExpiry(p.Expiry); err != nil {
			return nil, err
		}
	}
	if p.Created, err = f.Uint(PKCreated, 1, MaxTime); err != nil {
		return nil, err
	}
	if err := p.cross(); err != nil {
		return nil, err
	}
	return p, nil
}

// PolicyRecord is one current entry of the policy set with the record its
// carrier holds. Record is nil when the reader has not got the carrier.
type PolicyRecord struct {
	Entry  Entry
	Record *Policy
}

// Subject is what a reader has established about one subject before it asks
// what that subject may do in an organization.
type Subject struct {
	// Key is the subject's identity key.
	Key []byte
	// Member is true when Key is a current member of the organization.
	Member bool
	// Groups are the groups of the organization that hold Key. They count
	// only for a member.
	Groups [][GroupIDLen]byte
	// MemberOf reports whether Key is a current member of the other
	// organization ref names, and of ref's group when it names one. The
	// subject need not be a member of this organization. Nil means it is a
	// member of none.
	MemberOf func(ref OrgRef) bool
}

// Effective is the effective permission set of a subject at time now in the
// organization [hall, origin], over the current entries of its policy set:
// the union of what each binding that reaches the subject carries.
//
//   - A binding to a key or to a group of the organization reaches a member.
//   - A binding to another organization reaches a member of that
//     organization (and of the named group). It is not followed onward. A
//     role with more than 8 current kind 2 entries, counted from the
//     entries' qualifiers, gets nothing from any of them.
//   - A binding carries its role's permissions, attenuated, until its expiry.
//   - A role is read whole or not at all. Its permissions are the
//     intersection of every current definition of it; a definition whose
//     record the reader has not got, or whose fields do not match its entry
//     or this organization, counts as empty, so the role carries nothing.
//   - A binding whose record is missing or does not match gives nothing.
//
// A missing carrier can only narrow the result. Nothing subtracts.
// Permissions of the service "borg" are dropped. The result is ascending
// and holds no duplicate.
func Effective(hall string, origin [OriginLen]byte, s Subject, set []PolicyRecord, now time.Time) []string {
	counts := func(r PolicyRecord) bool {
		return r.Record != nil && r.Record.Of(hall, origin) && bytes.Equal(r.Record.Qualifier(), r.Entry.Qualifier)
	}
	defined := map[string][]string{}
	broken := map[string]bool{}
	orgBindings := map[string]int{}
	for _, r := range set {
		if CheckQualifier(SetPolicy, r.Entry.Qualifier) != nil {
			continue
		}
		kind, role := PolicyEntry(r.Entry.Qualifier)
		switch kind {
		case KindOrgBinding:
			orgBindings[role]++
		case KindDefinition:
			if !counts(r) {
				broken[role] = true
				continue
			}
			if have, ok := defined[role]; ok {
				defined[role] = Intersect(have, r.Record.Permissions)
			} else {
				defined[role] = append([]string(nil), r.Record.Permissions...)
			}
		}
	}
	held := map[string]bool{}
	for _, r := range set {
		if !counts(r) || !r.Record.IsBinding() || !r.Record.current(now) {
			continue
		}
		p := r.Record
		perms, ok := defined[p.Role]
		if !ok || broken[p.Role] {
			continue
		}
		reaches := false
		switch {
		case p.Kind == KindOrgBinding:
			reaches = orgBindings[p.Role] <= MaxOrgBindings && s.MemberOf != nil && s.MemberOf(*p.ToOrg)
		case !s.Member:
		case len(p.To) == GroupIDLen:
			for _, g := range s.Groups {
				if bytes.Equal(p.To, g[:]) {
					reaches = true
					break
				}
			}
		default:
			reaches = bytes.Equal(p.To, s.Key)
		}
		if !reaches {
			continue
		}
		if len(p.Permissions) > 0 {
			perms = Intersect(perms, p.Permissions)
		}
		for _, x := range perms {
			if q, err := ParsePermission(x); err == nil && q.Service != PermissionService {
				held[x] = true
			}
		}
	}
	out := make([]string, 0, len(held))
	for x := range held {
		out = append(out, x)
	}
	sort.Strings(out)
	return out
}

// current reports whether a binding's expiry has not passed, allowing the
// reader's clock the skew a grant's expiry allows.
func (p *Policy) current(now time.Time) bool {
	if p.Expiry == "" {
		return true
	}
	t, err := ParseExpiry(p.Expiry)
	if err != nil {
		return false
	}
	return now.Before(t.Add(ExpirySkew))
}

// Allows reports whether an effective set grants the asked permission,
// which carries no wildcard.
func Allows(effective []string, ask string) (bool, error) { return GrantsAny(effective, ask) }
