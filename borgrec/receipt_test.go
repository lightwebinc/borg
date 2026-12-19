package borgrec_test

import (
	"bytes"
	"context"
	"testing"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/record"

	"github.com/lightwebinc/borg/borgrec"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
)

func service(t *testing.T) (*ec.PrivateKey, wallet.Interface) {
	t.Helper()
	k, _ := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{0x66}, 32))
	w, err := wallet.NewCompletedProtoWallet(k)
	if err != nil {
		t.Fatal(err)
	}
	return k, w
}

func goodReceipt(by []byte) borgrec.Receipt {
	return borgrec.Receipt{
		Hall: v2.Hall, Origin: borgrec.Outpoint(v2.Label("o"), 0), By: by, Subject: v2.Alice.Pub(),
		Permission: "bweb/page/write", Allow: true, Reason: "allowed", Status: borgrec.StatusLive,
		Root: v2.Label("root"), RootHeight: 101, Tip: v2.Label("tip"), HeaderHeight: 120, Time: v2.Created,
	}
}

func TestReceiptSignVerify(t *testing.T) {
	k, w := service(t)
	r := goodReceipt(k.PubKey().Compressed())
	rec, sig, err := borgrec.SignReceipt(context.Background(), w, "", &r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := borgrec.VerifyReceipt(rec, sig)
	if err != nil || got.Hall != r.Hall || got.Root != r.Root || !bytes.Equal(got.By, r.By) {
		t.Fatalf("verify: %v", err)
	}
	if got.RootHeight != 101 || got.HeaderHeight != 120 || got.Time != v2.Created || !got.Allow || got.Tip != r.Tip ||
		got.Permission != r.Permission || got.Reason != r.Reason || got.Status != r.Status || got.Origin != r.Origin || !bytes.Equal(got.Subject, r.Subject) {
		t.Fatalf("round trip %+v", got)
	}
	// Every byte of the record and of the signature is covered.
	for i := range rec {
		b := append([]byte(nil), rec...)
		b[i] ^= 1
		if _, err := borgrec.VerifyReceipt(b, sig); err == nil {
			t.Fatalf("record byte %d flipped verifies", i)
		}
	}
	for i := range sig {
		s := append([]byte(nil), sig...)
		s[i] ^= 1
		if _, err := borgrec.VerifyReceipt(rec, s); err == nil {
			t.Fatalf("signature byte %d flipped verifies", i)
		}
	}
	// By another key: refused before it signs.
	r2 := goodReceipt(v2.Thief.Pub())
	if _, _, err := borgrec.SignReceipt(context.Background(), w, "", &r2); err == nil {
		t.Fatal("signed a receipt whose by is not the wallet")
	}
	if _, _, err := borgrec.SignReceipt(context.Background(), nil, "", &r); err == nil {
		t.Fatal("signed with no wallet")
	}
}

func TestReceiptRules(t *testing.T) {
	by := v2.Root.Pub()
	for _, c := range []struct {
		name string
		mut  func(r *borgrec.Receipt)
		want string
	}{
		{"ok", func(*borgrec.Receipt) {}, "ok"},
		{"halted", func(r *borgrec.Receipt) { r.Status = borgrec.StatusHalted }, "ok"},
		{"deny", func(r *borgrec.Receipt) { r.Allow, r.Reason = false, "not-held" }, "ok"},
		{"unverified", func(r *borgrec.Receipt) {
			r.Allow, r.Reason, r.Status, r.Root, r.Tip, r.RootHeight = false, "unverified", borgrec.StatusUnverified, [32]byte{}, [32]byte{}, 0
		}, "ok"},
		{"unverified-allow", func(r *borgrec.Receipt) {
			r.Status, r.Root, r.Tip, r.RootHeight = borgrec.StatusUnverified, [32]byte{}, [32]byte{}, 0
		}, "receipt"},
		{"unverified-with-root", func(r *borgrec.Receipt) {
			r.Allow, r.Reason, r.Status, r.Tip, r.RootHeight = false, "unverified", borgrec.StatusUnverified, [32]byte{}, 0
		}, "receipt"},
		{"unverified-with-tip", func(r *borgrec.Receipt) {
			r.Allow, r.Reason, r.Status, r.Root, r.RootHeight = false, "unverified", borgrec.StatusUnverified, [32]byte{}, 0
		}, "receipt"},
		{"unverified-with-height", func(r *borgrec.Receipt) {
			r.Allow, r.Reason, r.Status, r.Root, r.Tip = false, "unverified", borgrec.StatusUnverified, [32]byte{}, [32]byte{}
		}, "receipt"},
		{"live-without-root", func(r *borgrec.Receipt) { r.Root = [32]byte{} }, "receipt"},
		{"live-without-tip", func(r *borgrec.Receipt) { r.Tip = [32]byte{} }, "receipt"},
		{"live-without-height", func(r *borgrec.Receipt) { r.RootHeight = 0 }, "receipt"},
		{"status", func(r *borgrec.Receipt) { r.Status = "voided" }, "receipt"},
		{"allow-other-reason", func(r *borgrec.Receipt) { r.Reason = "not-held" }, "receipt"},
		{"deny-reason-allowed", func(r *borgrec.Receipt) { r.Allow = false }, "receipt"},
		{"reason-upper", func(r *borgrec.Receipt) { r.Allow, r.Reason = false, "Not-held" }, "receipt"},
		{"reason-empty", func(r *borgrec.Receipt) { r.Allow, r.Reason = false, "" }, "receipt"},
		{"reason-long", func(r *borgrec.Receipt) { r.Allow, r.Reason = false, "abcdefghijklmnopqrstuvwxyzabcdefg" }, "receipt"},
		{"reason-32", func(r *borgrec.Receipt) { r.Allow, r.Reason = false, "abcdefghijklmnopqrstuvwxyzabcdef" }, "ok"},
		{"root-above-headers", func(r *borgrec.Receipt) { r.RootHeight = 121 }, "receipt"},
		{"root-at-headers", func(r *borgrec.Receipt) { r.RootHeight = 120 }, "ok"},
		{"height-range", func(r *borgrec.Receipt) { r.HeaderHeight, r.RootHeight = 1<<32, 1 }, "range"},
		{"time-range", func(r *borgrec.Receipt) { r.Time = borgrec.MaxTime + 1 }, "range"},
		{"subject-not-a-key", func(r *borgrec.Receipt) { r.Subject = append([]byte{0x04}, r.Subject[1:]...) }, "identity"},
		{"by-anyone", func(r *borgrec.Receipt) { r.By = borgrec.AnyoneKey() }, "identity"},
		{"by-short", func(r *borgrec.Receipt) { r.By = r.By[:32] }, "identity"},
		{"hall", func(r *borgrec.Receipt) { r.Hall = "x" }, "hall"},
		{"permission", func(r *borgrec.Receipt) { r.Permission = "" }, "permission"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := goodReceipt(by)
			c.mut(&r)
			_, err := r.Encode()
			got := "ok"
			if err != nil {
				got = borgrec.Reason(err)
			}
			if got != c.want {
				t.Fatalf("%s (%v), want %s", got, err, c.want)
			}
		})
	}
}

// Bytes that are not the receipt's own encoding are refused, whatever
// their signature.
func TestReceiptDecode(t *testing.T) {
	r := goodReceipt(v2.Root.Pub())
	b, err := r.Encode()
	if err != nil {
		t.Fatal(err)
	}
	m, err := record.DecodeMap(b, borgrec.MaxReceipt)
	if err != nil {
		t.Fatal(err)
	}
	extra := append(cbor.Map(nil), m...)
	extra = append(extra, cbor.Pair{Key: uint64(14), Val: uint64(1)})
	eb, err := record.Encode(extra, nil, borgrec.MaxReceipt)
	if err == nil {
		if _, err := borgrec.DecodeReceipt(eb); err == nil {
			t.Fatal("a key above 13 decoded")
		}
	}
	for i, short := range [][]byte{b[:len(b)-1], nil, append(append([]byte(nil), b...), 0)} {
		if _, err := borgrec.DecodeReceipt(short); err == nil {
			t.Fatalf("case %d decoded", i)
		}
	}
	missing := cbor.Map{}
	for _, p := range m {
		if p.Key != uint64(borgrec.RKTime) {
			missing = append(missing, p)
		}
	}
	mb, err := record.Encode(missing, nil, borgrec.MaxReceipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := borgrec.DecodeReceipt(mb); borgrec.Reason(err) != "missing" {
		t.Fatalf("a receipt without a time: %v", err)
	}
	allowUint := cbor.Map{}
	for _, p := range m {
		if p.Key == uint64(borgrec.RKAllow) {
			p.Val = uint64(1)
		}
		allowUint = append(allowUint, p)
	}
	ab, err := record.Encode(allowUint, nil, borgrec.MaxReceipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := borgrec.DecodeReceipt(ab); borgrec.Reason(err) != "type" {
		t.Fatalf("allow as a number: %v", err)
	}
	// A field that breaks a rule is refused for that rule.
	badHall := cbor.Map{}
	for _, p := range m {
		if p.Key == uint64(borgrec.RKHall) {
			p.Val = "x"
		}
		badHall = append(badHall, p)
	}
	hb, err := record.Encode(badHall, nil, borgrec.MaxReceipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := borgrec.DecodeReceipt(hb); borgrec.Reason(err) != "hall" {
		t.Fatalf("a bad hall: %v", err)
	}
	got, err := borgrec.DecodeReceipt(b)
	if err != nil || got.Hall != r.Hall {
		t.Fatalf("decode: %v", err)
	}
}
