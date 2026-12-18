package borgrec_test

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/bsv-blockchain/go-sdk/script/interpreter"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/vectors2"
)

type vcase struct {
	Name   string            `json:"name"`
	Hex    map[string]string `json:"hex"`
	Input  map[string]any    `json:"input"`
	Expect map[string]any    `json:"expect"`
}

func load(t *testing.T, name string) []vcase {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testdata", "vectors", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []vcase `json:"cases"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatalf("%s holds no case", name)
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

func raw(t *testing.T, h string) []byte {
	t.Helper()
	b, err := hex.DecodeString(h)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func verdict(err error) string {
	if err != nil {
		return borgrec.Reason(err)
	}
	return "ok"
}

func idHex(id [32]byte) string { return hex.EncodeToString(id[:]) }

// The generator's file must be what is on disk: a vector nobody regenerated
// tests nothing.
func TestVectorsOnDisk(t *testing.T) {
	files, err := vectors2.Generate()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join("..", "testdata", "vectors", name))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s differs from the generator: run go run ./cmd/vectors", name)
		}
	}
}

func TestOrgVectors(t *testing.T) {
	for _, c := range load(t, "org-v2") {
		t.Run(c.Name, func(t *testing.T) {
			s, ok := c.Hex["script"]
			if !ok {
				if _, enc := c.Expect["encode"]; !enc && c.Name != "scripts-and-keys" {
					t.Fatal("a case this test does not read")
				}
				return
			}
			tok, err := borgrec.ReadTokenScript(raw(t, s))
			if got := verdict(err); got != c.Expect["read"] {
				t.Fatalf("read %s (%v), want %v", got, err, c.Expect["read"])
			}
			if err != nil {
				return
			}
			// The record on disk decodes and encodes to itself, and gives
			// the script back byte for byte.
			o, err := borgrec.DecodeOrg(raw(t, c.Hex["record"]))
			if err != nil {
				t.Fatal(err)
			}
			again, err := o.Encode()
			if err != nil || hex.EncodeToString(again) != c.Hex["record"] {
				t.Fatalf("record does not round trip: %v", err)
			}
			lock, err := borgrec.TokenScript(o, again, tok.Sig)
			if err != nil || hex.EncodeToString(lock) != s {
				t.Fatalf("script is not the record's: %v", err)
			}
			for key, kind := range map[string]borgrec.Kind{"anchor": borgrec.KindAnchor, "recoveryAnchor": borgrec.KindRecovery} {
				if got := borgrec.Classify(raw(t, c.Hex[key])); got != kind {
					t.Errorf("%s classifies as %q", key, got)
				}
			}
			if _, err := borgrec.CheckFirstTx(txOf(t, c.Hex["tx"])); err != nil {
				t.Errorf("first token: %v", err)
			}
		})
	}
}

func TestScriptsAndKeys(t *testing.T) {
	for _, c := range load(t, "org-v2") {
		if c.Name != "scripts-and-keys" {
			continue
		}
		root, dev, rec := raw(t, c.Hex["root"]), raw(t, c.Hex["device"]), raw(t, c.Hex["recovery"])
		for key, f := range map[string]func() ([]byte, error){
			"funding":        func() ([]byte, error) { return borgrec.FundingScript(dev) },
			"chainFunding":   func() ([]byte, error) { return borgrec.ChainFundingScript(root) },
			"anchor":         func() ([]byte, error) { return borgrec.AnchorScript(root) },
			"recoveryAnchor": func() ([]byte, error) { return borgrec.RecoveryScript(rec) },
			"custody":        func() ([]byte, error) { return borgrec.CustodyKey(root) },
		} {
			got, err := f()
			if err != nil || hex.EncodeToString(got) != c.Hex[key] {
				t.Errorf("%s: got %x (%v)", key, got, err)
			}
			if want, ok := c.Expect[key]; ok && string(borgrec.Classify(got)) != want {
				t.Errorf("%s classifies as %q, want %v", key, borgrec.Classify(got), want)
			}
		}
		return
	}
	t.Fatal("no scripts-and-keys case")
}

func TestStepVectors(t *testing.T) {
	ok, refused := 0, 0
	for _, c := range load(t, "step-v2") {
		t.Run(c.Name, func(t *testing.T) {
			step := txOf(t, c.Hex["step"])
			_, err := borgrec.CheckStepTx(txOf(t, c.Hex["parent"]), step)
			if got := verdict(err); got != c.Expect["verdict"] {
				t.Fatalf("verdict %s (%v), want %v", got, err, c.Expect["verdict"])
			}
			if idHex(borgrec.Txid(step)) != c.Expect["txid"] {
				t.Fatal("txid")
			}
			if err == nil {
				ok++
			} else {
				refused++
			}
		})
	}
	if ok < 15 || refused < 25 {
		t.Fatalf("%d admitted and %d refused: the family lost cases", ok, refused)
	}
}

func TestOriginVectors(t *testing.T) {
	for _, c := range load(t, "origin-v2") {
		t.Run(c.Name, func(t *testing.T) {
			switch c.Name {
			case "two-chains-under-one-key":
				a, err := borgrec.CheckFirstTx(txOf(t, c.Hex["a"]))
				if err != nil {
					t.Fatal(err)
				}
				b, err := borgrec.CheckFirstTx(txOf(t, c.Hex["b"]))
				if err != nil {
					t.Fatal(err)
				}
				if a.Org.Origin == b.Org.Origin || hex.EncodeToString(a.Org.Origin[:]) != c.Hex["originA"] ||
					hex.EncodeToString(b.Org.Origin[:]) != c.Hex["originB"] || string(a.Org.Org) != string(b.Org.Org) {
					t.Fatal("origins")
				}
			case "step-across-chains":
				_, err := borgrec.CheckStepTx(txOf(t, c.Hex["parent"]), txOf(t, c.Hex["step"]))
				if verdict(err) != c.Expect["verdict"] {
					t.Fatalf("%v", err)
				}
			case "origin-not-the-first-input":
				_, err := borgrec.CheckFirstTx(txOf(t, c.Hex["tx"]))
				if verdict(err) != c.Expect["verdict"] {
					t.Fatalf("%v", err)
				}
			case "chain-funding":
				tok, err := borgrec.CheckFirstTx(txOf(t, c.Hex["tx"]))
				if err != nil {
					t.Fatal(err)
				}
				for _, k := range []string{"funding", "fundingOfAnotherKey", "carrierFunding"} {
					if got := verdict(borgrec.CheckChainFunding(tok, raw(t, c.Hex[k]))); got != c.Expect[k] {
						t.Errorf("%s: %s, want %v", k, got, c.Expect[k])
					}
				}
			default:
				if !strings.HasPrefix(c.Name, "hall-") {
					t.Fatal("a case this test does not read")
				}
				if v := verdict(borgrec.CheckHall(str(c.Input["hall"]))); v != c.Expect["verdict"] {
					t.Fatalf("verdict %s, want %v", v, c.Expect["verdict"])
				}
			}
		})
	}
}

// mined builds a view from hex keys of the form name@height.
func mined(t *testing.T, hexes map[string]string) *vectors2.Mem {
	t.Helper()
	type at struct {
		h        uint32
		tx       *transaction.Transaction
		withheld bool
	}
	var all []at
	for k, v := range hexes {
		i := strings.LastIndexByte(k, '@')
		if i < 0 {
			continue
		}
		h, err := strconv.ParseUint(k[i+1:], 10, 32)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, at{uint32(h), txOf(t, v), strings.HasPrefix(k, "withheld:")})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].h < all[j].h })
	m := vectors2.NewMem()
	for _, a := range all {
		m.Mine(a.tx, a.h)
		m.TipAt = a.h
	}
	// A withheld transaction is mined, so the view names it as a spender,
	// and the view does not have it.
	for _, a := range all {
		if a.withheld {
			m.Hide(borgrec.Txid(a.tx))
		}
	}
	return m
}

func sameWalk(t *testing.T, w *borgrec.Walked, e map[string]any) {
	t.Helper()
	if w.Status != e["status"] {
		t.Fatalf("status %s, want %v", w.Status, e["status"])
	}
	if idHex(w.Tip) != e["tip"] {
		t.Fatalf("tip %s, want %v", idHex(w.Tip), e["tip"])
	}
	list := func(ids [][32]byte) string {
		s := make([]string, len(ids))
		for i, id := range ids {
			s[i] = idHex(id)
		}
		return strings.Join(s, ",")
	}
	want := func(v any) string {
		a, _ := v.([]any)
		s := make([]string, len(a))
		for i := range a {
			s[i], _ = a[i].(string)
		}
		return strings.Join(s, ",")
	}
	if list(w.Spine) != want(e["spine"]) || list(w.Steps) != want(e["steps"]) {
		t.Fatalf("path: spine %s steps %s", list(w.Spine), list(w.Steps))
	}
	if float64(w.RootHeight) != e["rootHeight"] {
		t.Fatalf("root height %d, want %v", w.RootHeight, e["rootHeight"])
	}
}

func TestSpineVectors(t *testing.T) {
	seen := map[string]bool{}
	admitted, refused, unverified := 0, 0, 0
	for _, c := range load(t, "spine-v2") {
		seen[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			if c.Hex["parent"] != "" {
				_, _, err := borgrec.CheckRootTx(txOf(t, c.Hex["parent"]), txOf(t, c.Hex["anchorTx"]), txOf(t, c.Hex["tx"]))
				if got := verdict(err); got != c.Expect["verdict"] {
					t.Fatalf("verdict %s (%v), want %v", got, err, c.Expect["verdict"])
				}
				if err == nil {
					admitted++
				} else {
					refused++
				}
				return
			}
			if c.Expect["status"] == "unverified" {
				unverified++
			}
			var first [32]byte
			copy(first[:], raw(t, c.Expect["first"].(string)))
			sameWalk(t, borgrec.Walk(mined(t, c.Hex), first), c.Expect)
		})
	}
	for _, n := range []string{"root-step", "resume", "handover", "anchor-of-another-chain", "halted", "root-step-on-a-malformed-step"} {
		if !seen[n] {
			t.Errorf("no %s case", n)
		}
	}
	if admitted < 3 || refused < 12 || unverified < 2 {
		t.Fatalf("%d admitted, %d refused, %d unverified: the family lost cases", admitted, refused, unverified)
	}
}

func heights(t *testing.T, v any) map[string]uint32 {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatal("no heights")
	}
	out := map[string]uint32{}
	for k, x := range m {
		out[k] = uint32(x.(float64))
	}
	return out
}

func at(t *testing.T, hexes map[string]string, hs map[string]uint32) *vectors2.Mem {
	t.Helper()
	keyed := map[string]string{}
	for k, h := range hs {
		if k != "tip" {
			keyed[k+"@"+strconv.Itoa(int(h))] = hexes[k]
		}
	}
	m := mined(t, keyed)
	m.TipAt = hs["tip"]
	return m
}

func TestRecoveryVectors(t *testing.T) {
	seen := map[string]bool{}
	bytesCases := 0
	for _, c := range load(t, "recovery-v2") {
		seen[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			switch {
			case c.Name == "descent-from-a-voided-root-token":
				first := borgrec.Txid(txOf(t, c.Hex["first"]))
				held := borgrec.Walk(at(t, c.Hex, heights(t, c.Expect["heldHeights"])), first)
				rec := borgrec.Walk(at(t, c.Hex, heights(t, c.Expect["recoveredHeights"])), first)
				other := borgrec.Walk(at(t, c.Hex, heights(t, c.Expect["otherHeights"])), borgrec.Txid(txOf(t, c.Hex["otherChainFirst"])))
				sameWalk(t, held, c.Expect["held"].(map[string]any))
				sameWalk(t, rec, c.Expect["recovered"].(map[string]any))
				if !borgrec.Descends(held, rec) || borgrec.Descends(held, other) {
					t.Fatal("descent")
				}
			case c.Name == "recover-to-self":
				m := mined(t, c.Hex)
				m.TipAt = heights(t, c.Expect["heights"])["tip"]
				sameWalk(t, borgrec.Walk(m, borgrec.Txid(txOf(t, c.Hex["first@101"]))), c.Expect["walk"].(map[string]any))
			case c.Hex["p"] != "":
				_, err := borgrec.CheckRecoveryTx(txOf(t, c.Hex["p"]), txOf(t, c.Hex["tx"]))
				if got := verdict(err); got != c.Expect["verdict"] {
					t.Fatalf("verdict %s (%v), want %v", got, err, c.Expect["verdict"])
				}
				bytesCases++
			case c.Name == "withheld-recovery-token":
				var first [32]byte
				copy(first[:], raw(t, c.Expect["first"].(string)))
				sameWalk(t, borgrec.Walk(mined(t, c.Hex), first), c.Expect)
				if c.Expect["status"] != "unverified" {
					t.Fatal("status")
				}
			default:
				m := at(t, c.Hex, heights(t, c.Expect["heights"]))
				sameWalk(t, borgrec.Walk(m, borgrec.Txid(txOf(t, c.Hex["first"]))), c.Expect["walk"].(map[string]any))
			}
		})
	}
	if bytesCases < 6 {
		t.Fatalf("%d recovery tokens judged from bytes: the family lost cases", bytesCases)
	}
	for _, n := range []string{"withheld-recovery-token", "window-1007", "window-1008", "window-1009", "reorganized-over-the-boundary", "recover-to-self", "descent-from-a-voided-root-token"} {
		if !seen[n] {
			t.Errorf("no %s case", n)
		}
	}
}

func TestFoldVectors(t *testing.T) {
	m := vectors2.NewMem()
	h := uint32(100)
	for _, c := range load(t, "fold-v2") {
		h++
		tx := m.Mine(txOf(t, c.Hex["tx"]), h)
		t.Run(c.Name, func(t *testing.T) {
			st, ok := borgrec.NewFolder(m).After(borgrec.Txid(tx))
			if !ok {
				t.Fatal("does not fold")
			}
			sets := c.Expect["sets"].(map[string]any)
			for k := borgrec.SetRoll; k <= borgrec.SetIndex; k++ {
				e := sets[k.String()].(map[string]any)
				r := st.State[k].Root()
				if st.Resolved[k] != e["resolved"] {
					t.Errorf("%s resolved %v, want %v", k, st.Resolved[k], e["resolved"])
				}
				if st.Resolved[k] && (float64(len(st.State[k])) != e["count"] || idHex(r) != e["root"]) {
					t.Errorf("%s: count %d root %x", k, len(st.State[k]), r)
				}
			}
		})
	}
}

// Every input of every script-valid transaction of the vectors runs under a
// script interpreter: the four locks are spendable as the contract says.
func TestLocksExecute(t *testing.T) {
	txs, err := vectors2.Transactions()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, tx := range txs {
		for i, in := range tx.Inputs {
			prev := in.SourceTxOutput()
			if prev == nil {
				t.Fatal("an input without its previous output")
			}
			if err := interpreter.NewEngine().Execute(interpreter.WithTx(tx, i, prev), interpreter.WithForkID(), interpreter.WithAfterGenesis()); err != nil {
				t.Fatalf("tx %s input %d: %v", tx.TxID(), i, err)
			}
			n++
		}
	}
	if n < 80 {
		t.Fatalf("only %d inputs ran", n)
	}
	t.Logf("%d inputs of %d transactions", n, len(txs))
}
