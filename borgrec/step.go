package borgrec

import (
	"bytes"
	"encoding/hex"
	"fmt"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/chaintoken"
)

// The actions of the service borg: what a signer's permission may cover.
const (
	PermAdmitGrant  = "borg/admit/grant"
	PermRevokeGrant = "borg/revoke/grant"
	PermIndexPage   = "borg/index/page"
	PermDropSigner  = "borg/drop/signer"
	permDefine      = "borg/define/"
	permBind        = "borg/bind/"
	permGroup       = "borg/group/"
)

// PermDefine is the permission to add or remove a definition of role.
func PermDefine(role string) string { return permDefine + role }

// PermBind is the permission to add or remove a binding of role.
func PermBind(role string) string { return permBind + role }

// PermGroup is the permission to add or remove a record of group: the
// identifier as 32 hexadecimal digits.
func PermGroup(group []byte) string { return permGroup + hex.EncodeToString(group) }

// Change is one change a step makes, with the permission every signing
// signer must hold for it.
type Change struct {
	Set        SetKind
	Add        bool
	Entry      Entry
	Drop       []byte // a dropped signer's key; the other fields are unset
	Permission string
}

// needs is the permission the entry's change needs.
func needs(k SetKind, add bool, e Entry) string {
	switch k {
	case SetRoll:
		if add {
			return PermAdmitGrant
		}
		return PermRevokeGrant
	case SetPolicy:
		kind, role := PolicyEntry(e.Qualifier)
		if kind == KindDefinition {
			return PermDefine(role)
		}
		return PermBind(role)
	case SetGroups:
		g, _, _ := GroupEntry(e.Qualifier)
		return PermGroup(g[:])
	}
	return PermIndexPage
}

// Changes lists every change the step makes against its parent: each entry
// of each list, and each signer the step leaves out.
func Changes(parent, step *Org) []Change {
	var out []Change
	for k := SetRoll; k <= SetIndex; k++ {
		for _, e := range step.Sets[k].Add {
			out = append(out, Change{Set: k, Add: true, Entry: e, Permission: needs(k, true, e)})
		}
		for _, e := range step.Sets[k].Remove {
			out = append(out, Change{Set: k, Entry: e, Permission: needs(k, false, e)})
		}
	}
	kept := map[string]bool{}
	for _, s := range step.Signers {
		kept[string(s.Key)] = true
	}
	for _, s := range parent.Signers {
		if !kept[string(s.Key)] {
			out = append(out, Change{Drop: s.Key, Permission: PermDropSigner})
		}
	}
	return out
}

// Holds reports whether the signer's permissions cover the asked one, by
// the matching of the permission grammar: `borg/bind/*` covers every role,
// `borg/group/*` every group, `borg/define/team-*` every role so named.
func (s *Signer) Holds(asked string) bool {
	ok, err := GrantsAny(s.Permissions, asked)
	return err == nil && ok
}

// SigningSigners are the parent's signers a step's `by` names, by position
// from 1. It refuses a `by` that is not exactly the parent's quorum of
// positions the parent has.
func SigningSigners(parent, step *Org) ([]Signer, error) {
	if step.IsRoot() || uint64(len(step.By)) != parent.Quorum {
		return nil, fmt.Errorf("%w: by names exactly the parent's quorum of its signers", ErrStep)
	}
	out := make([]Signer, len(step.By))
	for i, p := range step.By {
		if p < 1 || p > uint64(len(parent.Signers)) {
			return nil, fmt.Errorf("%w: by names a position the parent has no signer at", ErrStep)
		}
		out[i] = parent.Signers[p-1]
	}
	return out, nil
}

// CheckStep holds a step's record to its parent's: rules 2 to 4 of a
// well-formed step. Rule 1 (the input and its signatures) and rule 5 (no
// anchor) need the transaction (CheckStepTx).
//
// A token that spends a token output and fails here is not a token: hosts
// refuse it and readers show the chain halted at the parent.
func CheckStep(parent *Org, parentTxid [32]byte, step *Org) error {
	signing, err := SigningSigners(parent, step)
	if err != nil {
		return err
	}
	if step.Hall != parent.Hall || step.Origin != parent.Origin || !bytes.Equal(step.Org, parent.Org) ||
		step.Name != parent.Name || step.Opaque != parent.Opaque || !bytes.Equal(step.Recovery, parent.Recovery) {
		return fmt.Errorf("%w: hall, origin, org, name, opaque and recovery are the parent's", ErrStep)
	}
	if !sameExtra(parent.Extra, step.Extra) {
		return fmt.Errorf("%w: a step keeps the parent's keys above 17, byte for byte", ErrStep)
	}
	if step.Seq != parent.Seq+1 || step.Prev != parentTxid || step.Base != parentTxid {
		return fmt.Errorf("%w: seq is the parent's plus 1, prev and base its txid", ErrStep)
	}
	// Rule 3: the parent's signers, or the parent's with some left out.
	j := 0
	for _, s := range step.Signers {
		for j < len(parent.Signers) && !bytes.Equal(parent.Signers[j].Key, s.Key) {
			j++
		}
		if j == len(parent.Signers) || !sameStrings(parent.Signers[j].Permissions, s.Permissions) {
			return fmt.Errorf("%w: a step adds no signer and changes no signer's permissions", ErrStep)
		}
		j++
	}
	want := parent.Quorum
	if n := uint64(len(step.Signers)); n < want {
		want = n
	}
	if step.Quorum != want {
		return fmt.Errorf("%w: quorum is the parent's, or the signers left when fewer", ErrStep)
	}
	// Rule 4: every change is covered, for every signing signer.
	for _, c := range Changes(parent, step) {
		for i := range signing {
			if !signing[i].Holds(c.Permission) {
				return fmt.Errorf("%w: %s", ErrAuthority, c.Permission)
			}
		}
		if c.Set == SetRoll && c.Add && c.Drop == nil {
			issued := false
			for i := range signing {
				issued = issued || bytes.Equal(signing[i].Key, c.Entry.Qualifier)
			}
			if !issued {
				return fmt.Errorf("%w: a grant a step admits is issued by a signing signer", ErrAuthority)
			}
		}
	}
	return checkEpochsRise(&step.Sets[SetGroups])
}

// checkEpochsRise is the rule that epochs only move forward: a step that
// removes an entry of a group adds one of the same group whose epoch is
// above every epoch it removes of that group, and no added entry of that
// group is more than one above the highest it removes. So removing a
// rotation never makes an earlier epoch, and its receiving key, current
// again, and a removal cannot jump an epoch. Only the root's token is free
// of it.
func checkEpochsRise(s *SetField) error {
	removed, added := map[[GroupIDLen]byte]uint32{}, map[[GroupIDLen]byte]uint32{}
	for _, e := range s.Remove {
		g, ep, _ := GroupEntry(e.Qualifier)
		if v, ok := removed[g]; !ok || ep > v {
			removed[g] = ep
		}
	}
	for _, e := range s.Add {
		g, ep, _ := GroupEntry(e.Qualifier)
		if v, ok := added[g]; !ok || ep > v {
			added[g] = ep
		}
	}
	for g, r := range removed {
		if a, ok := added[g]; !ok || a <= r || uint64(a) > uint64(r)+1 {
			return fmt.Errorf("%w: a step that removes a group record adds one of the next epoch above the highest it removes", ErrRotation)
		}
	}
	return nil
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// CheckRoot holds a root token's record (the root's own: `by` [0]) to its
// parent's: the same hall and origin, the next seq, prev the parent's txid.
// The root may change everything else. The parent is the tip in a root
// step and the latest root token in a resume; which it is, and whether the
// anchor spent is the current one, are reader and index rules.
func CheckRoot(parent *Org, parentTxid [32]byte, tok *Org) error {
	if !tok.IsRoot() || tok.IsRecovery() {
		return fmt.Errorf("%w: not the root's token", ErrStep)
	}
	if tok.Hall != parent.Hall || tok.Origin != parent.Origin || tok.Seq != parent.Seq+1 || tok.Prev != parentTxid {
		return fmt.Errorf("%w: a root token keeps hall and origin, takes the next seq and names its parent", ErrStep)
	}
	return nil
}

// CheckAnchor holds the root token whose anchor a root token spends to the
// spender's parent, from bytes: a root token of the same hall and origin,
// whose root key is the parent's, at a seq no higher than the parent's.
func CheckAnchor(anchored, parent *Org) error {
	if !anchored.IsRoot() || anchored.Hall != parent.Hall || anchored.Origin != parent.Origin ||
		!bytes.Equal(anchored.Org, parent.Org) || anchored.Seq > parent.Seq {
		return fmt.Errorf("%w: the anchor spent is not one of this chain under the parent's root key", ErrStep)
	}
	return nil
}

// CheckRecoveryToken holds a recovery token's record (`by` [255]) to the
// root token p whose recovery anchor it spends: p is a root token with a
// recovery key, of the same hall and origin; the token names p as prev and
// takes the next seq. Its org and its own recovery key are free.
func CheckRecoveryToken(p *Org, pTxid [32]byte, tok *Org) error {
	if !tok.IsRecovery() {
		return fmt.Errorf("%w: not a recovery token", ErrStep)
	}
	if !p.IsRoot() || len(p.Recovery) == 0 {
		return fmt.Errorf("%w: a recovery token spends the recovery anchor of a root token that has one", ErrStep)
	}
	if tok.Hall != p.Hall || tok.Origin != p.Origin || tok.Seq != p.Seq+1 || tok.Prev != pTxid {
		return fmt.Errorf("%w: a recovery token keeps hall and origin, takes the next seq and names its root token", ErrStep)
	}
	return nil
}

// FieldKey is the key a token's field signature is under: the first key
// `by` names. For the root's token it is derive(org, "org") of the token's
// own org (the new key in a handover); for a recovery token
// derive(recovery, "recover") of the parent's recovery key; for a step
// derive(signer, "org") of the parent's signer at by[0]. parent is nil only
// at seq 0.
func FieldKey(parent, tok *Org) (*ec.PublicKey, error) {
	switch {
	case tok.IsRecovery():
		if parent == nil || len(parent.Recovery) == 0 {
			return nil, fmt.Errorf("%w: no recovery key to sign under", ErrStep)
		}
		return derive(RecoverDerivation, parent.Recovery)
	case tok.IsRoot():
		return derive(OrgDerivation, tok.Org)
	}
	if parent == nil || tok.By[0] > uint64(len(parent.Signers)) {
		return nil, fmt.Errorf("%w: by names a position the parent has no signer at", ErrStep)
	}
	return derive(OrgDerivation, parent.Signers[tok.By[0]-1].Key)
}

// VerifyFieldSig checks a token's field signature: strict low-S DER over
// SHA-256 of the tag and the record, under FieldKey.
func VerifyFieldSig(parent *Org, t *TokenOutput) error {
	k, err := FieldKey(parent, t.Org)
	if err != nil {
		return err
	}
	if chaintoken.CheckDER(t.Sig) != nil || !chaintoken.VerifyField(k, t.Signed(), t.Sig) {
		return ErrFieldSig
	}
	return nil
}

// InputKeys are the keys whose signatures the input that spends the
// parent's token output must carry: derive(org, "org") of the parent's root
// key for the root's token, and of each signer `by` names for a step.
func InputKeys(parent, tok *Org) ([]*ec.PublicKey, error) {
	if tok.IsRoot() {
		k, err := derive(OrgDerivation, parent.Org)
		if err != nil {
			return nil, err
		}
		return []*ec.PublicKey{k}, nil
	}
	signing, err := SigningSigners(parent, tok)
	if err != nil {
		return nil, err
	}
	out := make([]*ec.PublicKey, len(signing))
	for i := range signing {
		if out[i], err = derive(OrgDerivation, signing[i].Key); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// sameExtra reports whether two records carry the same unknown keys with
// the same values, by their encoding.
func sameExtra(a, b cbor.Map) bool {
	ea, errA := cbor.Encode(a)
	eb, errB := cbor.Encode(b)
	return errA == nil && errB == nil && bytes.Equal(ea, eb)
}
