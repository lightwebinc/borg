package authzvectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"math/big"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/pushdrop"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/enforce"
	"github.com/lightwebinc/borg/internal/readertest"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
)

// signWith signs rec under derivation d with key, as a wallet would.
func signWith(key *ec.PrivateKey, d pushdrop.Derivation, rec []byte) []byte {
	w, err := wallet.NewCompletedProtoWallet(key)
	if err != nil {
		panic(err)
	}
	h := sha256.Sum256(rec)
	res, err := w.CreateSignature(context.Background(), wallet.CreateSignatureArgs{
		EncryptionArgs:     wallet.EncryptionArgs{ProtocolID: d.Protocol, KeyID: d.KeyID, Counterparty: pushdrop.Anyone()},
		HashToDirectlySign: h[:],
	}, "")
	if err != nil {
		panic(err)
	}
	return res.Signature.Serialize()
}

// highS is sig with s replaced by n - s, encoded as DER by hand: the same
// signature in its malleated form.
func highS(sig []byte) []byte {
	s, err := ec.ParseDERSignature(sig)
	if err != nil {
		panic(err)
	}
	hs := new(big.Int).Sub(ec.S256().N, s.S)
	enc := func(x *big.Int) []byte {
		b := x.Bytes()
		if b[0]&0x80 != 0 {
			b = append([]byte{0}, b...)
		}
		return append([]byte{0x02, byte(len(b))}, b...)
	}
	body := append(enc(s.R), enc(hs)...)
	return append([]byte{0x30, byte(len(body))}, body...)
}

// receiptCases checks receipts alone: the allow's own, and each way one
// can be bent.
func receiptCases(f *file, v *enforce.Verdict) error {
	if v == nil {
		return fmt.Errorf("authzvectors: no allow to take a receipt from")
	}
	var bad error
	add := func(name, note string, rec, sig []byte, want string) {
		_, err := borgrec.VerifyReceipt(rec, sig)
		got := "ok"
		if err != nil {
			got = borgrec.Reason(err)
		}
		if got != want && bad == nil {
			bad = fmt.Errorf("authzvectors: receipt %s: %s (%v), want %s", name, got, err, want)
		}
		f.Cases = append(f.Cases, kase{Name: "receipt-" + name, Note: note,
			Hex: map[string]string{"receipt": hx(rec), "signature": hx(sig)}, Expect: map[string]any{"verify": got}})
	}
	rec, sig := v.Record, v.Signature
	svc := v.Receipt
	reenc := func(mut func(r *borgrec.Receipt)) []byte {
		r := svc
		mut(&r)
		b, err := r.Encode()
		if err != nil {
			panic(err)
		}
		return b
	}
	add("ok", "the first allow of world-base, as the service signed it", rec, sig, "ok")
	add("permission-changed", "the permission re-encoded as another, the signature kept", reenc(func(r *borgrec.Receipt) { r.Permission = "bweb/page/read" }), sig, "signature")
	add("by-changed", "by names another key, the signature kept", reenc(func(r *borgrec.Receipt) { r.By = v2.Thief.Pub() }), sig, "signature")
	add("signed-by-another-key", "by names the service; another key signs", rec, signWith(v2.Thief.Priv, borgrec.ReceiptDerivation, rec), "signature")
	add("signed-under-another-protocol", "the service's key under version 1's receipt protocol [1, \"authz decision\"]", rec,
		signWith(v2Service(), pushdrop.Derivation{Protocol: wallet.Protocol{SecurityLevel: wallet.SecurityLevelEveryApp, Protocol: "authz decision"}, KeyID: "receipt"}, rec), "signature")
	add("signed-under-another-key-id", "", rec, signWith(v2Service(), pushdrop.Derivation{Protocol: borgrec.ReceiptDerivation.Protocol, KeyID: "receipts"}, rec), "signature")
	add("high-s", "the same signature with s replaced by n - s", rec, highS(sig), "signature")
	add("magic", "key 0 of another record", bytes.Replace(rec, borgrec.MagicReceipt, []byte{'b', 'o', 'p', 0x02}, 1), sig, "magic")
	allowNotAllowed := bytes.Replace(rec, []byte("allowed"), []byte("abcdefg"), 1)
	add("allow-without-reason-allowed", "allow true with another reason", allowNotAllowed, signWith(v2Service(), borgrec.ReceiptDerivation, allowNotAllowed), "receipt")
	// Key 13 is the last pair: 0x0d, then the time as a 4-byte uint (0x1a).
	if n := len(rec); n < 6 || rec[n-6] != 0x0d || rec[n-5] != 0x1a {
		return fmt.Errorf("authzvectors: the receipt does not end with a 4-byte time")
	}
	time0 := append(append([]byte(nil), rec[:len(rec)-5]...), 0x00)
	add("time-0", "time 0, signed by the service: times run from 1 (spec section 2)", time0, signWith(v2Service(), borgrec.ReceiptDerivation, time0), "range")
	return bad
}

func v2Service() *ec.PrivateKey { return readertest.ServiceKey }
