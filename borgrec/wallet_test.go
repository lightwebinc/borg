package borgrec_test

import (
	"bytes"
	"context"
	"testing"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
)

func walletOf(t *testing.T, b byte) (*ec.PrivateKey, wallet.Interface) {
	t.Helper()
	k, _ := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{b}, 32))
	w, err := wallet.NewCompletedProtoWallet(k)
	if err != nil {
		t.Fatal(err)
	}
	return k, w
}

func spec(subject *ec.PublicKey, reveal bool) borgrec.GrantSpec {
	s := borgrec.GrantSpec{
		Hall: "example_hall_vkqzmtrwxp", Subject: subject, Serial: [32]byte{1}, Revocation: [borgrec.OriginLen]byte{2},
		Values:    map[string]string{"expiry": "2031-01-01T00:00:00Z", "scope": "member"},
		FieldKeys: map[string][32]byte{}, FieldIVs: map[string][32]byte{}, KeyringIVs: map[string][32]byte{}, Reveal: reveal,
	}
	for i, n := range borgrec.GrantFieldNames {
		s.FieldKeys[n], s.FieldIVs[n], s.KeyringIVs[n] = [32]byte{byte(10 + i)}, [32]byte{byte(20 + i)}, [32]byte{byte(30 + i)}
	}
	return s
}

// TestBuildGrantWallet: a grant built through a BRC-100 wallet only opens
// to its subject and its issuer as BuildGrant's does, and verifies.
func TestBuildGrantWallet(t *testing.T) {
	ctx := context.Background()
	ik, iw := walletOf(t, 0x41)
	_, sw := walletOf(t, 0x42)
	sub, _ := sw.GetPublicKey(ctx, wallet.GetPublicKeyArgs{IdentityKey: true}, "")
	for _, reveal := range []bool{false, true} {
		g, err := borgrec.BuildGrantWallet(ctx, iw, "test", spec(sub.PublicKey, reveal))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(g.Issuer, ik.PubKey().Compressed()) {
			t.Fatal("the issuer is not the wallet's identity")
		}
		rec, err := g.Encode()
		if err != nil {
			t.Fatal(err)
		}
		back, err := borgrec.DecodeGrant(rec)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if err := back.CheckCertificate(ctx); err != nil {
			t.Fatalf("signature: %v", err)
		}
		want, _ := borgrec.BuildGrant(ctx, ik, spec(sub.PublicKey, reveal))
		for _, open := range []func() (map[string]string, error){
			func() (map[string]string, error) { return back.OpenFields(ctx, sw) },
			func() (map[string]string, error) { return back.OpenFieldsAsIssuer(ctx, iw) },
		} {
			got, err := open()
			if err != nil {
				t.Fatal(err)
			}
			ref, _ := want.OpenFields(ctx, sw)
			for n, v := range ref {
				if got[n] != v {
					t.Fatalf("%s: %q, want %q", n, got[n], v)
				}
			}
		}
	}
}

// TestUnwrapIssuerSide: the issuer opens a wrap it made, with the key in
// its wallet; the member opens the same key; a wrong commitment fails.
func TestUnwrapIssuerSide(t *testing.T) {
	ctx := context.Background()
	ik, iw := walletOf(t, 0x51)
	mk, mw := walletOf(t, 0x52)
	k := [32]byte{7, 7, 7}
	eid := [32]byte{9}
	w, err := borgrec.Wrap(ctx, iw, ik.PubKey().Compressed(), mk.PubKey(), eid, 3, k)
	if err != nil {
		t.Fatal(err)
	}
	c := borgrec.Commitment(k)
	got, err := borgrec.UnwrapIssuerSide(ctx, iw, w, ik.PubKey().Compressed(), eid, 3, c)
	if err != nil || got != k {
		t.Fatalf("issuer side: %x %v", got, err)
	}
	if got, err := borgrec.Unwrap(ctx, mw, w, ik.PubKey(), eid, 3, c); err != nil || got != k {
		t.Fatalf("member side: %x %v", got, err)
	}
	if _, err := borgrec.UnwrapIssuerSide(ctx, iw, w, ik.PubKey().Compressed(), eid, 3, [32]byte{1}); err == nil {
		t.Fatal("a wrong commitment opened")
	}
	if _, err := borgrec.UnwrapIssuerSide(ctx, mw, w, mk.PubKey().Compressed(), eid, 3, c); err == nil {
		t.Fatal("a wrap opened as issued by its recipient")
	}
}
