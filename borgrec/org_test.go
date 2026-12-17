package borgrec_test

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/vectors2"
)

func label(s string) [32]byte { return sha256.Sum256([]byte(s)) }

// sample is a valid seq 0 record with two signers.
func sample() *borgrec.Org {
	return &borgrec.Org{
		Hall: vectors2.Hall, Org: vectors2.Root.Pub(), Name: "Example", Created: vectors2.Created,
		Signers: vectors2.Signers([]string{borgrec.PermAdmitGrant, borgrec.PermIndexPage}, vectors2.Devices[0], vectors2.Devices[1]),
		Quorum:  1, By: []uint64{borgrec.ByRoot}, Recovery: vectors2.Recovery.Pub(),
		Sets: vectors2.Empty(), Origin: borgrec.Outpoint(label("funding"), 3),
	}
}

// step is a valid step record after sample.
func step() *borgrec.Org {
	o := sample()
	o.Seq, o.Prev, o.Base, o.By = 1, label("parent"), label("parent"), []uint64{1}
	return o
}

func TestOrgRoundTrip(t *testing.T) {
	for name, o := range map[string]*borgrec.Org{"first": sample(), "step": step(), "no recovery": func() *borgrec.Org {
		o := sample()
		o.Recovery = nil
		return o
	}(), "opaque with entries": func() *borgrec.Org {
		o := sample()
		o.Opaque = true
		o.Sets[borgrec.SetPolicy], _ = vectors2.Apply(borgrec.State{}, []borgrec.Entry{
			{Commitment: label("a"), Qualifier: borgrec.PolicyQualifier(borgrec.KindDefinition, "moderator")},
			{Commitment: label("b"), Qualifier: borgrec.PolicyQualifier(borgrec.KindOrgBinding, "moderator")},
		}, nil)
		return o
	}()} {
		b, err := o.Encode()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		back, err := borgrec.DecodeOrg(b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		again, err := back.Encode()
		if err != nil || !bytes.Equal(b, again) {
			t.Fatalf("%s: does not round trip (%v)", name, err)
		}
	}
}

func TestOrgRefusals(t *testing.T) {
	custody, err := borgrec.CustodyKey(vectors2.Root.Pub())
	if err != nil {
		t.Fatal(err)
	}
	other := label("other")
	for _, c := range []struct {
		name   string
		base   func() *borgrec.Org
		mut    func(o *borgrec.Org)
		reason string
	}{
		{"hall grammar", sample, func(o *borgrec.Org) { o.Hall = "No" }, "hall"},
		{"root key length", sample, func(o *borgrec.Org) { o.Org = o.Org[:32] }, "identity"},
		{"root is the anyone key", sample, func(o *borgrec.Org) { o.Org = borgrec.AnyoneKey() }, "identity"},
		{"empty name", sample, func(o *borgrec.Org) { o.Name = "" }, "name"},
		{"created 0", sample, func(o *borgrec.Org) { o.Created = 0 }, "range"},
		{"nine signers", sample, func(o *borgrec.Org) { o.Signers = vectors2.Signers(nil, vectors2.Devices...) }, "signers"},
		{"signers descending", sample, func(o *borgrec.Org) { o.Signers[0], o.Signers[1] = o.Signers[1], o.Signers[0] }, "signers"},
		{"signer twice", sample, func(o *borgrec.Org) { o.Signers[1] = o.Signers[0] }, "signers"},
		{"nine permissions", sample, func(o *borgrec.Org) {
			o.Signers[0].Permissions = []string{"borg/bind/a", "borg/bind/b", "borg/bind/c", "borg/bind/d", "borg/bind/e", "borg/bind/f", "borg/bind/g", "borg/bind/h", "borg/bind/i"}
		}, "signers"},
		{"permissions descending", sample, func(o *borgrec.Org) {
			o.Signers[0].Permissions = []string{borgrec.PermIndexPage, borgrec.PermAdmitGrant}
		}, "signers"},
		{"permission of another service", sample, func(o *borgrec.Org) { o.Signers[0].Permissions = []string{"bweb/site/write"} }, "permission"},
		{"permission over 80 bytes", sample, func(o *borgrec.Org) {
			o.Signers[0].Permissions = []string{"borg/define/" + string(bytes.Repeat([]byte("a"), 70))}
		}, "permission"},
		{"quorum 0 with signers", sample, func(o *borgrec.Org) { o.Quorum = 0 }, "signers"},
		{"quorum over the signers", sample, func(o *borgrec.Org) { o.Quorum = 3 }, "signers"},
		{"quorum without signers", sample, func(o *borgrec.Org) { o.Signers = nil }, "signers"},
		{"by empty", step, func(o *borgrec.Org) { o.By = nil }, "signers"},
		{"by position 9", step, func(o *borgrec.Org) { o.By = []uint64{9} }, "signers"},
		{"by descending", step, func(o *borgrec.Org) { o.By = []uint64{2, 1} }, "signers"},
		{"by root with a signer", step, func(o *borgrec.Org) { o.By = []uint64{0, 1} }, "signers"},
		{"recovery is the root", sample, func(o *borgrec.Org) { o.Recovery = o.Org }, "identity"},
		{"recovery is the anyone key", sample, func(o *borgrec.Org) { o.Recovery = borgrec.AnyoneKey() }, "identity"},
		{"signer is the root", sample, func(o *borgrec.Org) { o.Signers = []borgrec.Signer{{Key: o.Org}} }, "signers"},
		{"signer is the recovery key", sample, func(o *borgrec.Org) { o.Signers = []borgrec.Signer{{Key: o.Recovery}} }, "signers"},
		{"signer is the custody key", sample, func(o *borgrec.Org) { o.Signers = []borgrec.Signer{{Key: custody}} }, "signers"},
		{"seq 0 with prev", sample, func(o *borgrec.Org) { o.Prev = other }, "chain"},
		{"seq 0 with base", sample, func(o *borgrec.Org) { o.Base = other }, "chain"},
		{"seq 1 without prev", step, func(o *borgrec.Org) { o.Prev = [32]byte{} }, "chain"},
		{"step with another base", step, func(o *borgrec.Org) { o.Base = other }, "chain"},
		{"first token by a signer", sample, func(o *borgrec.Org) { o.By = []uint64{1} }, "signers"},
		{"first token by the recovery key", sample, func(o *borgrec.Org) { o.By = []uint64{borgrec.ByRecovery} }, "signers"},
		{"first token with a count beyond its add", sample, func(o *borgrec.Org) { o.Sets[borgrec.SetRoll].Count = 1 }, "count"},
		{"first token that removes", sample, func(o *borgrec.Org) {
			o.Sets[borgrec.SetIndex].Remove = []borgrec.Entry{{Commitment: other}}
		}, "count"},
		{"65 adds", step, func(o *borgrec.Org) {
			var a []borgrec.Entry
			for i := 0; i < 65; i++ {
				a = append(a, borgrec.Entry{Commitment: [32]byte{byte(i)}})
			}
			o.Sets[borgrec.SetIndex].Add = a
		}, "set"},
		{"adds descending", step, func(o *borgrec.Org) {
			o.Sets[borgrec.SetIndex].Add = []borgrec.Entry{{Commitment: [32]byte{2}}, {Commitment: [32]byte{1}}}
		}, "set"},
		{"adds and removes one commitment", step, func(o *borgrec.Org) {
			o.Sets[borgrec.SetIndex].Add = []borgrec.Entry{{Commitment: other}}
			o.Sets[borgrec.SetIndex].Remove = []borgrec.Entry{{Commitment: other}}
		}, "set"},
		{"index count over its bound", step, func(o *borgrec.Org) { o.Sets[borgrec.SetIndex].Count = borgrec.MaxIndex + 1 }, "set"},
		{"roll qualifier is not a key", step, func(o *borgrec.Org) {
			o.Sets[borgrec.SetRoll].Add = []borgrec.Entry{{Commitment: other, Qualifier: []byte{1, 2, 3}}}
		}, "qualifier"},
		{"policy qualifier of kind 3", step, func(o *borgrec.Org) {
			o.Sets[borgrec.SetPolicy].Add = []borgrec.Entry{{Commitment: other, Qualifier: []byte{3, 'a'}}}
		}, "qualifier"},
		{"policy qualifier without a role", step, func(o *borgrec.Org) {
			o.Sets[borgrec.SetPolicy].Add = []borgrec.Entry{{Commitment: other, Qualifier: []byte{0}}}
		}, "qualifier"},
		{"groups qualifier of 15 bytes", step, func(o *borgrec.Org) {
			o.Sets[borgrec.SetGroups].Add = []borgrec.Entry{{Commitment: other, Qualifier: make([]byte, 15)}}
		}, "qualifier"},
		{"index qualifier not empty", step, func(o *borgrec.Org) {
			o.Sets[borgrec.SetIndex].Add = []borgrec.Entry{{Commitment: other, Qualifier: []byte{0}}}
		}, "qualifier"},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := c.base()
			if _, err := o.Encode(); err != nil {
				t.Fatalf("the base record: %v", err)
			}
			c.mut(o)
			_, err := o.Encode()
			if got := verdict(err); got != c.reason {
				t.Fatalf("got %s (%v), want %s", got, err, c.reason)
			}
		})
	}
}

// Bytes a decoder must refuse whatever wrote them.
func TestDecodeOrgRefusals(t *testing.T) {
	good, err := sample().Encode()
	if err != nil {
		t.Fatal(err)
	}
	magicAt := bytes.Index(good, borgrec.MagicOrg)
	if magicAt < 0 {
		t.Fatal("no magic")
	}
	v1 := append([]byte(nil), good...)
	v1[magicAt+3] = 0x01
	group := append([]byte(nil), good...)
	group[magicAt+2] = 'g'
	short := append([]byte(nil), good...)
	short[0]-- // one pair fewer than the map holds
	for _, c := range []struct {
		name   string
		b      []byte
		reason string
	}{
		{"empty", nil, "cbor"},
		{"truncated", good[:len(good)-1], "cbor"},
		{"trailing byte", append(append([]byte(nil), good...), 0), "cbor"},
		{"version 1 magic", v1, "magic"},
		{"another record's magic", group, "magic"},
		{"map header one short", short, "cbor"},
		{"over 16,384 bytes", make([]byte, borgrec.MaxOrgRecord+1), "too-large"},
	} {
		_, err := borgrec.DecodeOrg(c.b)
		if got := verdict(err); got != c.reason {
			t.Errorf("%s: got %s (%v), want %s", c.name, got, err, c.reason)
		}
	}
	// The refusals of Encode are those of Decode: a record a writer could
	// not make is not read either. Checked on the cross rules by patching
	// the quorum byte of valid bytes.
	o := sample()
	o.Quorum = 2
	two, _ := o.Encode()
	if len(two) != len(good) {
		t.Fatal("unexpected lengths")
	}
	diff := -1
	for i := range good {
		if good[i] != two[i] {
			diff = i
		}
	}
	bad := append([]byte(nil), good...)
	bad[diff] = 3
	if _, err := borgrec.DecodeOrg(bad); verdict(err) != "signers" {
		t.Fatalf("quorum 3 of 2 decoded: %v", err)
	}
}

// The size bound and the list bounds are separate rules. One list of 64
// entries of the widest qualifier fits beside 8 signers of 8 permissions of
// 80 bytes; every list of every set at 64 does not, and is refused by size.
func TestOrgSize(t *testing.T) {
	full := func() *borgrec.Org {
		o := step()
		o.Signers = vectors2.Signers(nil, vectors2.Devices[:8]...)
		for i := range o.Signers {
			for j := 0; j < 8; j++ {
				o.Signers[i].Permissions = append(o.Signers[i].Permissions, "borg/define/"+string(bytes.Repeat([]byte{byte('a' + j)}, 68)))
			}
		}
		return o
	}
	role := string(bytes.Repeat([]byte("r"), 64))
	widest := map[borgrec.SetKind][]byte{
		borgrec.SetRoll: vectors2.Root.Pub(), borgrec.SetPolicy: borgrec.PolicyQualifier(borgrec.KindBinding, role),
		borgrec.SetGroups: make([]byte, 20), borgrec.SetIndex: nil,
	}
	all := full()
	for k := borgrec.SetRoll; k <= borgrec.SetIndex; k++ {
		o := full()
		for i := 0; i < borgrec.MaxDelta; i++ {
			e := borgrec.Entry{Commitment: [32]byte{1, byte(i)}, Qualifier: widest[k]}
			o.Sets[k].Add = append(o.Sets[k].Add, e)
			all.Sets[k].Add = append(all.Sets[k].Add, e)
			all.Sets[k].Remove = append(all.Sets[k].Remove, borgrec.Entry{Commitment: [32]byte{2, byte(i)}, Qualifier: widest[k]})
		}
		b, err := o.Encode()
		if err != nil {
			t.Fatalf("64 adds to %s beside the largest signer list: %v", k, err)
		}
		t.Logf("%s: %d of %d bytes", k, len(b), borgrec.MaxOrgRecord)
	}
	if _, err := all.Encode(); verdict(err) != "too-large" {
		t.Fatalf("every list at its bound: %v", err)
	}
}
