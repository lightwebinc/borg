package enforce_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/enforce"
	"github.com/lightwebinc/borg/internal/readertest"
	v2 "github.com/lightwebinc/borg/internal/vectors2"
	"github.com/lightwebinc/borg/reader"
)

var (
	ctx = context.Background()
	now = time.Unix(v2.Created, 0).UTC()
)

func clock() time.Time { return now }

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// worldOf rebuilds a world from an authz-v2 world case, by the file's
// note alone.
func worldOf(t *testing.T, hexes map[string]string, input map[string]any) *readertest.World {
	t.Helper()
	w := readertest.New()
	trees := map[string]*transaction.Transaction{}
	for k, h := range hexes {
		if id, ok := strings.CutPrefix(k, "tree:"); ok {
			tx, err := transaction.NewTransactionFromHex(h)
			if err != nil {
				t.Fatal(err)
			}
			trees[id] = tx
		}
	}
	for k, h := range hexes {
		switch {
		case strings.HasPrefix(k, "tree:"):
		case strings.HasPrefix(k, "pending:"):
			var o [borgrec.OriginLen]byte
			copy(o[:], unhex(t, strings.TrimPrefix(k, "pending:")))
			w.Unmined(o)
		case strings.HasPrefix(k, "carrier:"), strings.HasPrefix(k, "hidden-carrier:"):
			tx, err := transaction.NewTransactionFromHex(h)
			if err != nil {
				t.Fatal(err)
			}
			tree := trees[hex.EncodeToString(tx.Inputs[0].SourceTXID[:])]
			if tree == nil {
				t.Fatalf("no tree for %s", k)
			}
			c := w.Publish(tx, tree)
			if strings.HasPrefix(k, "hidden-") {
				w.HideCarrier(c)
			}
		default:
			name, at, _ := strings.Cut(k, "@")
			height, err := strconv.ParseUint(at, 10, 32)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := transaction.NewTransactionFromHex(h)
			if err != nil {
				t.Fatal(err)
			}
			id := w.Mine(tx, uint32(height))
			if strings.HasPrefix(name, "withheld:") {
				w.Withhold(id)
			}
		}
	}
	w.Tip = uint32(input["tip"].(float64))
	w.Lag = uint32(input["lag"].(float64))
	return w
}

// TestAuthzVectors decides every verdict of authz-v2.json from the bytes
// the file carries, by a reader built only from what the file says.
func TestAuthzVectors(t *testing.T) {
	b, err := os.ReadFile("../testdata/vectors/authz-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []struct {
			Name   string            `json:"name"`
			Hex    map[string]string `json:"hex"`
			Input  map[string]any    `json:"input"`
			Expect map[string]any    `json:"expect"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	worlds := map[string]*readertest.World{}
	n := 0
	for _, c := range f.Cases {
		if strings.HasPrefix(c.Name, "receipt-") {
			n++
			t.Run(c.Name, func(t *testing.T) {
				_, err := borgrec.VerifyReceipt(unhex(t, c.Hex["receipt"]), unhex(t, c.Hex["signature"]))
				got := "ok"
				if err != nil {
					got = borgrec.Reason(err)
				}
				if got != c.Expect["verify"] {
					t.Fatalf("verify %s (%v), want %v", got, err, c.Expect["verify"])
				}
			})
			continue
		}
		if strings.HasPrefix(c.Name, "world-") {
			worlds[c.Name] = worldOf(t, c.Hex, c.Input)
			continue
		}
		n++
		t.Run(c.Name, func(t *testing.T) {
			w := worlds[c.Input["world"].(string)]
			r := w.Reader()
			r.Now = clock
			var origin [borgrec.OriginLen]byte
			copy(origin[:], unhex(t, c.Input["origin"].(string)))
			e := &enforce.Enforcer{Reader: r, Hall: c.Input["hall"].(string), Origin: origin, Strict: c.Input["strict"].(bool), Now: clock, Wallet: readertest.ServiceWallet()}
			v, _ := e.Allow(ctx, unhex(t, c.Input["subject"].(string)), c.Input["permission"].(string))
			rc := v.Receipt
			got := map[string]any{"allow": v.Allow, "reason": v.Reason, "status": rc.Status,
				"root": hex.EncodeToString(rc.Root[:]), "rootHeight": float64(rc.RootHeight), "tip": hex.EncodeToString(rc.Tip[:]),
				"receipt": hex.EncodeToString(v.Record), "signature": hex.EncodeToString(v.Signature)}
			for k, want := range c.Expect {
				if got[k] != want {
					t.Errorf("%s: %v, want %v", k, got[k], want)
				}
			}
			if rc.Allow != v.Allow || rc.Reason != v.Reason || rc.Time != uint64(now.Unix()) || rc.Permission != c.Input["permission"] {
				t.Errorf("receipt %+v", rc)
			}
			if got, err := borgrec.VerifyReceipt(v.Record, v.Signature); err != nil || got.Allow != v.Allow {
				t.Errorf("verify: %v", err)
			}
		})
	}
	if n < 20 {
		t.Fatalf("%d verdicts", n)
	}
}

func fixture(t *testing.T) (*readertest.Fixture, *reader.Reader) {
	t.Helper()
	f := readertest.NewFixture()
	r := f.W.Reader()
	r.Now = clock
	return f, r
}

func TestEnforcerReceipt(t *testing.T) {
	f, r := fixture(t)
	e := &enforce.Enforcer{Reader: r, Hall: f.A.Hall, Origin: f.A.Origin, Now: clock, Wallet: readertest.ServiceWallet()}
	v, err := e.Allow(ctx, v2.Alice.Pub(), "bweb/page/write")
	if err != nil || !v.Allow {
		t.Fatalf("allow: %v %v", v.Reason, err)
	}
	rc := v.Receipt
	if rc.Root != borgrec.Txid(f.A.Tx[0]) || rc.RootHeight != 101 || rc.Tip != f.A.Tip() || rc.Status != borgrec.StatusLive ||
		rc.HeaderHeight != uint64(f.W.Tip) || string(rc.By) != string(readertest.ServiceKey.PubKey().Compressed()) || rc.Hall != f.A.Hall || rc.Origin != f.A.Origin || string(rc.Subject) != string(v2.Alice.Pub()) {
		t.Fatalf("receipt %+v", rc)
	}
	f.W.SpendErr = errors.New("down")
	v, err = e.Allow(ctx, v2.Alice.Pub(), "bweb/page/write")
	if err == nil || v.Allow || v.Reason != enforce.ReasonUnverified || v.Receipt.Status != borgrec.StatusUnverified || v.Receipt.Root != [32]byte{} {
		t.Fatalf("unverified: %+v %v", v, err)
	}
}

func TestEnforcerReasons(t *testing.T) {
	f, r := fixture(t)
	e := &enforce.Enforcer{Reader: r, Hall: f.A.Hall, Origin: borgrec.Outpoint(v2.Label("none"), 0), Wallet: readertest.ServiceWallet()}
	if v, err := e.Allow(ctx, v2.Alice.Pub(), "bweb/page/write"); v.Allow || v.Reason != enforce.ReasonNoOrg || !errors.Is(err, reader.ErrNoOrg) {
		t.Fatalf("no org: %+v %v", v, err)
	}
	e = &enforce.Enforcer{Reader: &reader.Reader{}, Hall: f.A.Hall, Origin: f.A.Origin, Wallet: readertest.ServiceWallet()}
	if v, _ := e.Allow(ctx, v2.Alice.Pub(), "bweb/page/write"); v.Allow || v.Reason != enforce.ReasonNoReader {
		t.Fatalf("no reader: %+v", v)
	}
	// A rollback: the same reader's memory, then a world one block short.
	e = &enforce.Enforcer{Reader: r, Hall: f.A.Hall, Origin: f.A.Origin, Wallet: readertest.ServiceWallet()}
	if v, _ := e.Allow(ctx, v2.Alice.Pub(), "bweb/page/write"); !v.Allow {
		t.Fatal(v.Reason)
	}
	g := readertest.NewFixture()
	g.W.Tip = g.W.Height(g.A.Tip()) - 1
	r2 := g.W.Reader()
	r2.Memory, r2.Now = r.Memory, clock
	e2 := &enforce.Enforcer{Reader: r2, Hall: g.A.Hall, Origin: g.A.Origin, Wallet: readertest.ServiceWallet()}
	if v, _ := e2.Allow(ctx, v2.Alice.Pub(), "bweb/page/write"); v.Allow || v.Reason != enforce.ReasonRollback {
		t.Fatalf("rollback: %+v", v)
	}
}

func TestDeciderAnyOrgAndReuse(t *testing.T) {
	f, r := fixture(t)
	t0 := now
	d := &enforce.Decider{Reader: r, AllowFor: time.Minute, DenyFor: 10 * time.Second, Now: func() time.Time { return t0 }}
	ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write")
	if err != nil || !ok {
		t.Fatalf("A: %v %v", ok, err)
	}
	// Organization B, read by the same Decider: carol is a member there,
	// with no binding of B's at all.
	ok, err = d.Allows(ctx, f.B.Hall, f.B.Origin, v2.Carol.Pub(), "bweb/page/read")
	if err != nil || ok {
		t.Fatalf("B: %v %v", ok, err)
	}

	// Unbind alice; the allow is reused until AllowFor, then read again.
	f.A.Step(readertest.Dev, nil, []borgrec.Entry{f.E["bind/alice"]})
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write"); !ok {
		t.Fatal("the allow was not reused")
	}
	t0 = now.Add(30 * time.Second)
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write"); !ok {
		t.Fatal("the allow was held for less than AllowFor")
	}
	t0 = now.Add(time.Minute)
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write"); ok {
		t.Fatal("an allow outlived AllowFor")
	}
	// Bind her again: the deny is reused for DenyFor only.
	f.A.Step(readertest.Dev, []borgrec.Entry{f.E["bind/alice"]}, nil)
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write"); ok {
		t.Fatal("the deny was not reused")
	}
	t0 = t0.Add(10 * time.Second)
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write"); !ok {
		t.Fatal("a deny outlived DenyFor")
	}
	// Forget drops the reused allow.
	f.A.Step(readertest.Dev, nil, []borgrec.Entry{f.E["bind/alice"]})
	d.Forget()
	if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write"); ok {
		t.Fatal("Forget kept an allow")
	}
}

// A read that fails is an error and a deny, and is never reused.
func TestDeciderErrorNotReused(t *testing.T) {
	f, r := fixture(t)
	d := &enforce.Decider{Reader: r, Now: clock}
	f.W.SpendErr = errors.New("down")
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write"); ok || err == nil {
		t.Fatalf("got %v %v", ok, err)
	}
	f.W.SpendErr = nil
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write"); !ok || err != nil {
		t.Fatalf("got %v %v", ok, err)
	}
	if ok, err := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/*"); ok || err == nil {
		t.Fatalf("a wildcard ask: %v %v", ok, err)
	}
}

func TestDeciderStrict(t *testing.T) {
	f, r := fixture(t)
	f.A.Halt(readertest.Dev)
	for _, strict := range []bool{false, true} {
		d := &enforce.Decider{Reader: r, Strict: strict, Now: clock}
		if ok, _ := d.Allows(ctx, f.A.Hall, f.A.Origin, v2.Alice.Pub(), "bweb/page/write"); ok == strict {
			t.Fatalf("strict %v: %v", strict, ok)
		}
	}
}

// An Enforcer that cannot sign denies: no unsigned allow leaves it.
func TestEnforcerUnsigned(t *testing.T) {
	f, r := fixture(t)
	e := &enforce.Enforcer{Reader: r, Hall: f.A.Hall, Origin: f.A.Origin}
	v, err := e.Allow(ctx, v2.Alice.Pub(), "bweb/page/write")
	if !errors.Is(err, enforce.ErrNoWallet) || v.Allow || v.Reason != enforce.ReasonUnsigned || v.Record != nil {
		t.Fatalf("got %+v %v", v, err)
	}
}
