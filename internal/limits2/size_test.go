// Package limits2 measures the records and transactions of version 2 at
// their largest, so that docs/limits.md quotes sizes a program produced
// rather than estimates. Run it with -v to print the table:
//
//	GOWORK=off go test -v -run TestSizes ./internal/limits2/
package limits2

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
	v "github.com/lightwebinc/borg/internal/vectors2"
)

// hall is the longest hall identifier: a 31-byte name and the suffix.
var hall = strings.Repeat("h", borgrec.MaxHallName) + "_vkqzmtrwxp"

// keys are n distinct compressed keys, ascending.
func keys(n int, salt byte) [][]byte {
	var out [][]byte
	for i := 0; i < n; i++ {
		b := bytes.Repeat([]byte{salt}, 30)
		_, pub := ec.PrivateKeyFromBytes(append(b, byte(i>>8), byte(i)))
		out = append(out, pub.Compressed())
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i], out[j]) < 0 })
	return out
}

// perm is the i-th of a run of distinct permissions of n bytes, ascending
// in i.
func perm(service string, i, n int) string {
	p := fmt.Sprintf("%s/%s/%03d", service, strings.Repeat("a", 32), i)
	return p + strings.Repeat("r", n-len(p))
}

// perms are count distinct permissions of n bytes under service.
func perms(service string, count, n int) []string {
	var out []string
	for i := 0; i < count; i++ {
		out = append(out, perm(service, i, n))
	}
	return out
}

// entries are n entries of a set, ascending by commitment, each with the
// set's widest qualifier.
func entries(k borgrec.SetKind, n int) []borgrec.Entry {
	var q []byte
	switch k {
	case borgrec.SetRoll:
		q = v.Root.Pub()
	case borgrec.SetPolicy:
		q = borgrec.PolicyQualifier(borgrec.KindDefinition, strings.Repeat("r", borgrec.MaxRole))
	case borgrec.SetGroups:
		q = borgrec.GroupQualifier(v.GroupID("g"), 1<<32-1)
	}
	var out []borgrec.Entry
	for i := 0; i < n; i++ {
		out = append(out, borgrec.Entry{Commitment: v.Label("%s/%d", k, i), Qualifier: q})
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].Commitment[:], out[j].Commitment[:]) < 0 })
	return out
}

// org is a root token's record with every field at its largest: 8
// signers of 8 permissions of 80 bytes, a recovery key, a 64-byte name,
// and add added and rem removed entries in each set listed.
func org(t *testing.T, add, rem int, sets ...borgrec.SetKind) *borgrec.Org {
	t.Helper()
	var signers []borgrec.Signer
	for _, k := range keys(borgrec.MaxSigners, 0x41) {
		signers = append(signers, borgrec.Signer{Key: k, Permissions: perms("borg", borgrec.MaxSignerPermissions, borgrec.MaxSignerPermission)})
	}
	o := &borgrec.Org{Hall: hall, Org: v.Root.Pub(), Seq: 1 << 40, Prev: v.Label("prev"), Base: v.Label("base"),
		Name: strings.Repeat("n", borgrec.MaxName), Opaque: true, Created: borgrec.MaxTime, Signers: signers, Quorum: borgrec.MaxSigners,
		By: []uint64{borgrec.ByRoot}, Recovery: v.Recovery.Pub(), Sets: v.Empty(), Origin: borgrec.Outpoint(v.Label("origin"), 1<<31)}
	for _, k := range sets {
		all := entries(k, add+rem)
		f := &o.Sets[k]
		f.Count, f.Root = borgrec.MaxSet, v.Label("root/%s", k)
		if k == borgrec.SetIndex {
			f.Count = borgrec.MaxIndex
		}
		f.Add, f.Remove = all[:add], all[add:]
	}
	return o
}

func head() borgrec.Head {
	return borgrec.Head{Hall: hall, Origin: borgrec.Outpoint(v.Label("origin"), 1<<31), Issuer: v.Root.Pub()}
}

// scope is a 512-byte scope: five tokens of a 32-byte verb and a 64-byte
// qualifier, and a 22-byte verb.
func scope() string {
	tok := strings.Repeat("v", 32) + ":" + strings.Repeat("q", 64)
	return strings.Repeat(tok+",", 5) + strings.Repeat("v", 22)
}

// grant is a grant with a 512-byte scope, its reveal published.
func grant(t *testing.T) []byte {
	t.Helper()
	h := head()
	s := borgrec.GrantSpec{Hall: h.Hall, Origin: h.Origin, Subject: v.Alice.Priv.PubKey(), Serial: v.Label("serial"),
		Revocation: borgrec.Outpoint(v.Label("tree"), 1<<31),
		Values:     map[string]string{"expiry": "9999-12-31T23:59:59Z", "scope": scope()},
		FieldKeys:  map[string][32]byte{}, FieldIVs: map[string][32]byte{}, KeyringIVs: map[string][32]byte{}, Reveal: true}
	for _, n := range borgrec.GrantFieldNames {
		s.FieldKeys[n], s.FieldIVs[n], s.KeyringIVs[n] = v.Label("key/%s", n), v.Label("iv/%s", n), v.Label("ring/%s", n)
	}
	g, err := borgrec.BuildGrant(context.Background(), v.Root.Priv, s)
	if err != nil {
		t.Fatal(err)
	}
	return enc(t, g)
}

// group is a group record of 64 adds, 64 removals and 64 wraps.
func group(t *testing.T) []byte {
	t.Helper()
	ks := keys(2*borgrec.MaxDelta, 0x42)
	var add, remove [][]byte
	for i, k := range ks {
		if i%2 == 0 {
			add = append(add, k)
		} else {
			remove = append(remove, k)
		}
	}
	var wraps [][32]byte
	for i := 0; i < borgrec.MaxWraps; i++ {
		wraps = append(wraps, v.Label("wrap/%d", i))
	}
	sort.Slice(wraps, func(i, j int) bool { return bytes.Compare(wraps[i][:], wraps[j][:]) < 0 })
	g := &borgrec.Group{Head: head(), Group: v.GroupID("g"), Seq: 1 << 40, Prev: v.Label("prev"), Name: strings.Repeat("n", borgrec.MaxName),
		Epoch: 1<<32 - 1, EpochSeq: 1 << 40, Commitment: v.Label("commitment"), Add: add, Remove: remove, Count: borgrec.MaxMembers,
		Members: v.Label("members"), RotateOnJoin: true, RotateEvery: 1<<32 - 1, Wraps: wraps, Created: borgrec.MaxTime, Receive: v.Bob.Pub()}
	return enc(t, g)
}

// wrap is a wrap record of 16 wraps, each made as the command makes it.
func wrap(t *testing.T) []byte {
	t.Helper()
	w, err := wallet.NewCompletedProtoWallet(v.Root.Priv)
	if err != nil {
		t.Fatal(err)
	}
	r := &borgrec.WrapRecord{Head: head(), Group: v.GroupID("g"), Epoch: 1<<32 - 1, EpochID: v.Label("epoch")}
	for _, k := range keys(borgrec.MaxEntries, 0x43) {
		pub, err := ec.PublicKeyFromBytes(k)
		if err != nil {
			t.Fatal(err)
		}
		e, err := borgrec.Wrap(context.Background(), w, v.Root.Pub(), pub, r.EpochID, 1<<32-1, v.Label("epoch key"))
		if err != nil {
			t.Fatal(err)
		}
		r.Entries = append(r.Entries, e)
	}
	return enc(t, r)
}

// policy is a kind 2 binding with 24 permissions of 242 bytes (the longest
// the grammar allows), a 64-byte role and another organization's group.
func policy(t *testing.T) []byte {
	t.Helper()
	g := v.GroupID("other")
	p := &borgrec.Policy{Head: head(), Kind: borgrec.KindOrgBinding, Role: strings.Repeat("r", borgrec.MaxRole),
		Permissions: perms(strings.Repeat("s", 16), borgrec.MaxPermissions, 16+1+32+1+192),
		ToOrg:       &borgrec.OrgRef{Hall: hall, Origin: borgrec.Outpoint(v.Label("other"), 1<<31), Group: &g},
		Expiry:      "9999-12-31T23:59:59Z", Created: borgrec.MaxTime}
	return enc(t, p)
}

// page is a sealed index page: its size is fixed.
func page(t *testing.T) []byte {
	t.Helper()
	p := &borgrec.Page{Head: head(), Group: v.GroupID("index"), Epoch: 1<<32 - 1, Sealed: make([]byte, borgrec.PageSealedLen), Created: borgrec.MaxTime}
	return enc(t, p)
}

func enc(t *testing.T, r interface{ Encode() ([]byte, error) }) []byte {
	t.Helper()
	b, err := r.Encode()
	if err != nil {
		t.Fatalf("%T: %v", r, err)
	}
	return b
}

// rootToken is the token transaction of o, a root token: the token, the
// anchor and the recovery anchor, spending the parent's token output and
// anchor and a fee coin, as the command builds it.
func rootToken(o *borgrec.Org) int {
	tree := v.ChainTree(v.Root, 3, "limits")
	one := []*ec.PrivateKey{v.Root.Child(borgrec.KeyOrg)}
	tx := v.Token(o, v.Root.Child(borgrec.KeyOrg),
		v.In{Tx: tree, Vout: 0, Keys: one, Unlock: v.UnlockRoot},
		v.In{Tx: tree, Vout: 1, Keys: []*ec.PrivateKey{v.Root.Child(borgrec.KeyAnchor)}, Unlock: v.UnlockOne},
		v.In{Tx: tree, Vout: 2, Keys: one, Unlock: v.UnlockOne})
	return len(tx.Bytes())
}

// carrier is the carrier transaction of rec.
func carrier(rec []byte) int {
	tree := v.FundingTree(v.Root, 1, "limits")
	return len(v.CarrierTx(v.Root, rec, tree, 0, v.CarrierOpts{}).Bytes())
}

// TestSizes measures the largest record of each kind and its transaction,
// and holds each to its bound.
func TestSizes(t *testing.T) {
	var lines []string
	row := func(what string, rec, tx, bound int) {
		lines = append(lines, fmt.Sprintf("%-72s record %6d  tx %6d  bound %6d", what, rec, tx, bound))
		if rec > bound {
			t.Errorf("%s: %d bytes, over its bound of %d", what, rec, bound)
		}
	}
	for _, c := range []struct {
		what     string
		add, rem int
		sets     []borgrec.SetKind
	}{
		{"organization: largest signers, no set changes", 0, 0, nil},
		{"organization: largest signers, roll 64 added", 64, 0, []borgrec.SetKind{borgrec.SetRoll}},
		{"organization: largest signers, policy 64 added", 64, 0, []borgrec.SetKind{borgrec.SetPolicy}},
		{"organization: largest signers, groups 64 added", 64, 0, []borgrec.SetKind{borgrec.SetGroups}},
		{"organization: largest signers, index 64 added", 64, 0, []borgrec.SetKind{borgrec.SetIndex}},
	} {
		o := org(t, c.add, c.rem, c.sets...)
		rec := enc(t, o)
		row(c.what, len(rec), rootToken(o), borgrec.MaxOrgRecord)
	}
	// What the signers at their largest take of the record.
	full := org(t, 0, 0)
	bare := org(t, 0, 0)
	bare.Signers, bare.Quorum = nil, 0
	lines = append(lines, fmt.Sprintf("organization: the 8 largest signers take %d of its %d bytes", len(enc(t, full))-len(enc(t, bare)), len(enc(t, full))))
	// Every list of every set at 64 is over the bound: the record refuses
	// to encode, and a change that large takes more than one token.
	all := org(t, borgrec.MaxDelta, borgrec.MaxDelta, borgrec.SetRoll, borgrec.SetPolicy, borgrec.SetGroups, borgrec.SetIndex)
	if _, err := all.Encode(); err == nil {
		t.Error("an organization record with every list at 64 encoded")
	}
	// How many entries of the widest qualifier (the policy set's) one
	// record takes beside the largest signers: its add list full, then
	// its remove list.
	most := 0
	for n := 1; n <= 2*borgrec.MaxDelta; n++ {
		add := min(n, borgrec.MaxDelta)
		if _, err := org(t, add, n-add, borgrec.SetPolicy).Encode(); err != nil {
			break
		}
		most = n
	}
	o := org(t, borgrec.MaxDelta, most-borgrec.MaxDelta, borgrec.SetPolicy)
	row(fmt.Sprintf("organization: largest signers, policy %d added %d removed (the most)", borgrec.MaxDelta, most-borgrec.MaxDelta),
		len(enc(t, o)), rootToken(o), borgrec.MaxOrgRecord)
	for _, c := range []struct {
		what string
		rec  []byte
	}{
		{"grant: 512-byte scope, revealed", grant(t)},
		{"group record: 64 add, 64 remove, 64 wraps", group(t)},
		{"wrap record: 16 wraps", wrap(t)},
		{"policy record: kind 2, 24 permissions of 242 bytes", policy(t)},
		{"index page", page(t)},
	} {
		row(c.what, len(c.rec), carrier(c.rec), borgrec.MaxCarrierRecord)
	}
	for _, l := range lines {
		t.Log(l)
	}
}
