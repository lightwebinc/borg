package reader_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/readertest"
	"github.com/lightwebinc/borg/reader"
)

type vcase struct {
	Name   string            `json:"name"`
	Hex    map[string]string `json:"hex"`
	Expect json.RawMessage   `json:"expect"`
}

type walkWant struct {
	Status     string   `json:"status"`
	Spine      []string `json:"spine"`
	Steps      []string `json:"steps"`
	Tip        string   `json:"tip"`
	RootHeight uint32   `json:"rootHeight"`
	First      string   `json:"first"`
}

func loadCases(t *testing.T, name string) []vcase {
	t.Helper()
	b, err := os.ReadFile("../testdata/vectors/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []vcase `json:"cases"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f.Cases
}

func txOf(t *testing.T, h string) *transaction.Transaction {
	t.Helper()
	tx, err := transaction.NewTransactionFromHex(h)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func hx(b []byte) string { return hex.EncodeToString(b) }

func ids(a [][32]byte) []string {
	out := []string{}
	for _, id := range a {
		out = append(out, hx(id[:]))
	}
	return out
}

// readFirst reads the organization whose seq 0 token is first.
func readFirst(t *testing.T, r *reader.Reader, first *transaction.Transaction) (*reader.Org, error) {
	t.Helper()
	tok, err := borgrec.ReadToken(first)
	if err != nil {
		t.Fatal(err)
	}
	return r.Read(context.Background(), tok.Org.Hall, tok.Org.Origin)
}

// checkWalk holds what the reader read to what the vector's walk says.
func checkWalk(t *testing.T, o *reader.Org, err error, want walkWant) {
	t.Helper()
	if want.Status == borgrec.StatusUnverified {
		if !errors.Is(err, reader.ErrUnverified) || o.Status != borgrec.StatusUnverified {
			t.Fatalf("want unverified, got %v %v", o.Status, err)
		}
		// every unverified vector is a token withheld or not yet deep:
		// no evidence fails, so the answer is to wait
		if !errors.Is(err, reader.ErrNotYet) {
			t.Fatalf("want not yet, got %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	w := o.Walk
	if o.Status != want.Status || strings.Join(ids(w.Spine), ",") != strings.Join(want.Spine, ",") ||
		strings.Join(ids(w.Steps), ",") != strings.Join(want.Steps, ",") || hx(w.Tip[:]) != want.Tip || w.RootHeight != want.RootHeight {
		t.Fatalf("walk %s %v %v %x %d, want %+v", o.Status, ids(w.Spine), ids(w.Steps), w.Tip, w.RootHeight, want)
	}
}

// mineKeyed mines the vector's transactions named key@height, withholding
// from hosts those named withheld:key@height. It returns the world and the
// transactions by key.
func mineKeyed(t *testing.T, hexes map[string]string) (*readertest.World, map[string]*transaction.Transaction) {
	t.Helper()
	w := readertest.New()
	byKey := map[string]*transaction.Transaction{}
	for k, h := range hexes {
		name, at, ok := strings.Cut(k, "@")
		if !ok {
			t.Fatalf("key %q has no height", k)
		}
		height, err := strconv.ParseUint(at, 10, 32)
		if err != nil {
			t.Fatal(err)
		}
		tx := txOf(t, h)
		id := w.Mine(tx, uint32(height))
		if strings.HasPrefix(name, "withheld:") {
			w.Withhold(id)
			name = strings.TrimPrefix(name, "withheld:")
		}
		byKey[name] = tx
	}
	return w, byKey
}

// TestSpineVectors reads every walk of spine-v2.json through a host and a
// spend source, each transaction held to the headers.
func TestSpineVectors(t *testing.T) {
	n := 0
	moved := map[string]bool{}
	for _, c := range append(loadCases(t, "spine-v2"), loadCases(t, "recovery-v2")...) {
		var want walkWant
		if err := json.Unmarshal(c.Expect, &want); err != nil || want.Status == "" {
			continue
		}
		n++
		t.Run(c.Name, func(t *testing.T) {
			w, _ := mineKeyed(t, c.Hex)
			var first *transaction.Transaction
			for _, h := range c.Hex {
				tx := txOf(t, h)
				if id := borgrec.Txid(tx); hx(id[:]) == want.First {
					first = tx
				}
			}
			o, err := readFirst(t, w.Reader(), first)
			checkWalk(t, o, err, want)
			if want.Status != borgrec.StatusUnverified {
				moved[c.Name] = checkCreator(t, o, c.Hex)
			}
		})
	}
	if n == 0 {
		t.Fatal("no walk vectors")
	}
	// the creator stays the seq 0 key past a handover
	if !moved["handover"] || !moved["after-handover"] || moved["steps"] {
		t.Fatalf("creator against the tip's root: %v", moved)
	}
}

// TestRecoveryVectors reads every walk of recovery-v2.json, and the
// descent case with one reader across the two reads.
func TestRecoveryVectors(t *testing.T) {
	for _, c := range loadCases(t, "recovery-v2") {
		var e struct {
			Heights          map[string]uint32 `json:"heights"`
			Walk             *walkWant         `json:"walk"`
			Held             *walkWant         `json:"held"`
			Recovered        *walkWant         `json:"recovered"`
			HeldHeights      map[string]uint32 `json:"heldHeights"`
			RecoveredHeights map[string]uint32 `json:"recoveredHeights"`
			First            string            `json:"first"`
		}
		if err := json.Unmarshal(c.Expect, &e); err != nil {
			t.Fatal(err)
		}
		switch {
		case e.Walk != nil:
			t.Run(c.Name, func(t *testing.T) {
				var w *readertest.World
				var first *transaction.Transaction
				if _, ok := c.Hex["first"]; ok {
					w = readertest.New()
					for k, h := range c.Hex {
						w.Mine(txOf(t, h), e.Heights[k])
					}
					first = txOf(t, c.Hex["first"])
				} else {
					var by map[string]*transaction.Transaction
					w, by = mineKeyed(t, c.Hex)
					first = by["first"]
				}
				w.Tip = e.Heights["tip"]
				o, err := readFirst(t, w.Reader(), first)
				checkWalk(t, o, err, *e.Walk)
			})
		case e.Held != nil:
			t.Run(c.Name, func(t *testing.T) {
				held := readertest.New()
				for _, k := range []string{"first", "rootToken"} {
					held.Mine(txOf(t, c.Hex[k]), e.HeldHeights[k])
				}
				held.Tip = e.HeldHeights["tip"]
				r := held.Reader()
				first := txOf(t, c.Hex["first"])
				o, err := readFirst(t, r, first)
				checkWalk(t, o, err, *e.Held)

				rec := readertest.New()
				for _, k := range []string{"first", "rootToken", "recoveryToken"} {
					rec.Mine(txOf(t, c.Hex[k]), e.RecoveredHeights[k])
				}
				rec.Tip = e.RecoveredHeights["tip"]
				r2 := rec.Reader()
				r2.Memory = r.Memory
				held1, _ := o.Creator()
				o, err = readFirst(t, r2, first)
				checkWalk(t, o, err, *e.Recovered)
				// the creator stays the seq 0 key past a recovery
				if !checkCreator(t, o, c.Hex) {
					t.Fatal("the recovered root is the creator: the case moves no root")
				}
				if cr, _ := o.Creator(); !bytes.Equal(held1, cr) {
					t.Fatal("the recovery changed the creator")
				}
			})
		}
	}
}

// TestFoldVectors mines fold-v2.json's chain in order and holds the state
// the reader folds after its tip to the vector's state after that token.
func TestFoldVectors(t *testing.T) {
	type setWant struct {
		Count    uint64 `json:"count"`
		Resolved bool   `json:"resolved"`
		Root     string `json:"root"`
	}
	type foldWant struct {
		Txid string             `json:"txid"`
		Sets map[string]setWant `json:"sets"`
		Roll []string           `json:"roll"`
	}
	w := readertest.New()
	wants := map[string]foldWant{}
	var first *transaction.Transaction
	for i, c := range loadCases(t, "fold-v2") {
		tx := txOf(t, c.Hex["tx"])
		if i == 0 {
			first = tx
		}
		w.Mine(tx, uint32(101+i))
		var f foldWant
		if err := json.Unmarshal(c.Expect, &f); err != nil {
			t.Fatal(err)
		}
		wants[f.Txid] = f
	}
	o, err := readFirst(t, w.Reader(), first)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := wants[hx(o.Walk.Tip[:])]
	if !ok {
		t.Fatal("the tip is no token of the vectors")
	}
	for k := borgrec.SetRoll; k <= borgrec.SetIndex; k++ {
		sw := f.Sets[k.String()]
		root := o.Sets.State[k].Root()
		if o.Sets.Resolved[k] != sw.Resolved || (sw.Resolved && (uint64(len(o.Sets.State[k])) != sw.Count || hx(root[:]) != sw.Root)) {
			t.Fatalf("set %s: %v %d %x, want %+v", k, o.Sets.Resolved[k], len(o.Sets.State[k]), root, sw)
		}
	}
	t.Logf("tip %x, %d tokens on the walk", o.Walk.Tip[:4], len(o.Walk.Spine)+len(o.Walk.Steps))
}
