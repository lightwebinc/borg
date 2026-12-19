package module

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/overlay/lookup"
	"github.com/bsv-blockchain/go-sdk/transaction"

	bmodule "github.com/lightwebinc/bcommon/module"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
	"github.com/lightwebinc/borg/internal/vectors2"
)

func clock() time.Time { return time.Unix(vectors2.Created, 0) }

func feed(t *testing.T, e *engine, h *vectors2.Host, hd *vectors2.Blocks) {
	t.Helper()
	for _, s := range h.Steps {
		hd.TipAt = s.Tip
		if s.BEEF == nil {
			continue
		}
		if err := e.submit(s.BEEF); err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
	}
	hd.TipAt = vectors2.HostTip
}

func report(e *engine, k index.Org) string {
	b, _ := json.Marshal(e.m.LS.Index.View(context.Background(), k).Report())
	return string(b)
}

// TestTheScenarioThroughTheEngine admits the host scenario through the
// manager and the lookup service, and answers from storage.
func TestTheScenarioThroughTheEngine(t *testing.T) {
	h := vectors2.BuildHost()
	e := newEngine(t, h.B, nil, clock)
	feed(t, e, h, h.B)
	origin := hex.EncodeToString(h.A.Origin[:])
	a := e.lookup(t, map[string]any{"class": "path", "hall": vectors2.Hall, "origin": origin})
	if a.Type != lookup.AnswerTypeOutputList || len(a.Outputs) != 6 {
		t.Fatalf("path: %s %d", a.Type, len(a.Outputs))
	}
	hyd := a.Result.([]bmodule.HydratedOutput)
	var c map[string]any
	if err := json.Unmarshal(hyd[0].Context, &c); err != nil || c["seq"].(float64) != 0 {
		t.Fatalf("context %s", hyd[0].Context)
	}
	f := e.lookup(t, map[string]any{"class": "set", "hall": vectors2.Hall, "origin": origin, "set": "roll"})
	if f.Type != lookup.AnswerTypeFreeform || f.Result.(*index.SetAnswer).Count != 2 {
		t.Fatalf("set: %+v", f)
	}
	if e.host.count("borg_admitted_total", map[string]string{"kind": "recovery"}) != 1 || e.host.count("borg_admitted_total", map[string]string{"kind": "group"}) != 2 {
		t.Fatal(e.host.counters)
	}
	// A question the service refuses is an error, and one of a hall the
	// host does not carry too.
	if _, err := e.m.LS.Lookup(context.Background(), &lookup.LookupQuestion{Service: borgrec.LookupService, Query: []byte(`{"class":"history"}`)}); err == nil {
		t.Fatal("history answered")
	}
	q := `{"class":"org","hall":"partner_hall_qmzkvtwrxp","origin":"` + origin + `"}`
	if _, err := e.m.LS.Lookup(context.Background(), &lookup.LookupQuestion{Service: borgrec.LookupService, Query: []byte(q)}); err == nil {
		t.Fatal("another hall answered")
	}
}

// TestARefusalIsNeverRecorded: a malformed submission of a genuine txid,
// first, does not suppress the genuine one; a token refused while the
// host's headers lag is not yet, and admitted once they catch up.
func TestARefusalIsNeverRecorded(t *testing.T) {
	h := vectors2.BuildHost()
	e := newEngine(t, h.B, nil, clock)
	t0, t1 := h.Txs["token-0"], h.Txs["token-1"]
	for _, s := range h.Steps[:4] {
		if err := e.submit(s.BEEF); err != nil {
			t.Fatal(err)
		}
	}
	if r, notYet := refusal(e.submit(h.B.BEEF(t1))); r != "beef" || notYet {
		t.Fatalf("%s %v", r, notYet)
	}
	h.B.TipAt = 101
	if r, notYet := refusal(e.submit(h.B.BEEF(t0, t1))); r != "unmined" || !notYet {
		t.Fatalf("%s %v", r, notYet)
	}
	h.B.TipAt = vectors2.HostTip
	if err := e.submit(h.B.BEEF(t0, t1)); err != nil {
		t.Fatal(err)
	}
	if e.host.count("borg_refused_total", map[string]string{"reason": "beef"}) != 1 || e.host.count("borg_refused_total", map[string]string{"reason": "unmined"}) != 1 {
		t.Fatal(e.host.counters)
	}
}

// TestRestore: a host restarted from its journal file, and one restored
// from the engine's storage alone, answer as the host that admitted.
func TestRestore(t *testing.T) {
	h := vectors2.BuildHost()
	d := t.TempDir()
	j, err := NewFileJournal(d)
	if err != nil {
		t.Fatal(err)
	}
	e := newEngine(t, h.B, j, clock)
	feed(t, e, h, h.B)
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	want := report(e, h.A)
	if !strings.Contains(want, "voided") {
		t.Fatal(want)
	}

	j2 := &FileJournal{Path: filepath.Join(d, JournalFile)}
	again := newEngine(t, h.B, j2, clock)
	if got := report(again, h.A); got != want {
		t.Fatalf("from the journal:\n%s\nwant\n%s", got, want)
	}

	var outs []bmodule.Output
	for _, o := range e.st.outs {
		outs = append(outs, *o)
	}
	host := newFakeHost()
	c := &Config{Halls: []string{vectors2.Hall}, StateDir: t.TempDir(), RetentionDays: FloorDays}
	m, err := Mount(host, c, nil, &MemoryJournal{}, h.B, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.LS.Restore(context.Background(), outs, e.st); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(m.LS.Index.View(context.Background(), h.A).Report()); string(got) != want {
		t.Fatalf("from storage:\n%s\nwant\n%s", got, want)
	}
}

// trees is a chain source over the scenario's transactions.
type trees struct{ h *vectors2.Host }

func (s trees) find(txid string) *transaction.Transaction {
	for _, st := range s.h.Steps {
		for _, tx := range st.Txs {
			if tx.TxID().String() == txid {
				return tx
			}
		}
	}
	return nil
}

func (s trees) TxRaw(_ context.Context, txid string) ([]byte, error) {
	if tx := s.find(txid); tx != nil {
		return tx.Bytes(), nil
	}
	return nil, context.Canceled
}

func (s trees) Proof(_ context.Context, txid string) (*transaction.MerklePath, uint32, error) {
	if tx := s.find(txid); tx != nil && tx.MerklePath != nil {
		return tx.MerklePath, tx.MerklePath.BlockHeight, nil
	}
	return nil, 0, context.Canceled
}

// TestReplay fills a host that knows one carrier of the organization from
// a sibling that holds everything: the canonical path, the state's
// carriers and the wraps. The voided token is on no path a class answers.
func TestReplay(t *testing.T) {
	h := vectors2.BuildHost()
	full := newEngine(t, h.B, nil, clock)
	feed(t, full, h, h.B)
	empty := newEngine(t, h.B, nil, clock)
	empty.m.LS.trees = trees{h: h}
	if err := empty.submit(h.Steps[0].BEEF); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var cursor any
	for call := 0; call < 50; call++ {
		ans, err := empty.m.LS.Replay(ctx, &bmodule.ReplayRequest{Topic: topic, Peer: "sibling", Ask: full.ask, Cursor: cursor,
			Applied: func(_ context.Context, id chainhash.Hash) (bool, error) {
				empty.st.mu.Lock()
				defer empty.st.mu.Unlock()
				return empty.st.applied[id], nil
			}})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range ans.Objects {
			if err := empty.submit(o.BEEF); err != nil {
				t.Fatalf("call %d: %s %s: %v", call, o.Kind, o.Txid, err)
			}
		}
		// The one entry whose carrier nobody holds is a gap on every walk.
		for _, n := range ans.Notes {
			if !strings.Contains(n, "the peer has none") {
				t.Fatalf("call %d: %v", call, ans.Notes)
			}
		}
		cursor = ans.Cursor
		if ans.Done {
			break
		}
	}
	var want, got map[string]any
	_ = json.Unmarshal([]byte(report(full, h.A)), &want)
	_ = json.Unmarshal([]byte(report(empty, h.A)), &got)
	// The voided token recovery-6 folds on is replayed by txid, so the
	// rebuilt host folds the same sets (none absent, none unresolved).
	if len(want["voided"].([]any)) != 1 {
		t.Fatalf("voided: %v", want["voided"])
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replayed:\n%v\nwant\n%v", got, want)
	}
	if _, err := empty.m.LS.Replay(ctx, &bmodule.ReplayRequest{Topic: "tm_other_x"}); err != bmodule.ErrNoReplay {
		t.Fatal(err)
	}
}

func TestPricesAreRefused(t *testing.T) {
	env := map[string]string{"BORG_HALLS": vectors2.Hall, "BORG_STATE_DIR": "/var/lib/borg", "BORG_HEADERS_URL": "http://127.0.0.1:1",
		"BORG_PRICES": "org=5", "BORG_LISTEN": "127.0.0.1:9", "BORG_PAYEE_KEY": strings.Repeat("11", 32)}
	if _, err := ParseConfig(func(k string) string { return env[k] }); err == nil {
		t.Fatal("a free class priced")
	}
	delete(env, "BORG_PRICES")
	if _, err := ParseConfig(func(k string) string { return env[k] }); err != nil {
		t.Fatal(err)
	}
}

// Spec section 9.3: the eviction of a committed carrier is refused and the
// index keeps it; an uncommitted one is dropped.
func TestEvictionOfACommittedCarrierRefused(t *testing.T) {
	h := vectors2.BuildHost()
	e := newEngine(t, h.B, nil, clock)
	feed(t, e, h, h.B)
	ctx := context.Background()
	g0 := borgrec.Txid(h.Txs["group-0"])
	if err := e.m.LS.OutputEvicted(ctx, &transaction.Outpoint{Txid: chainhash.Hash(g0)}); !errors.Is(err, ErrCommitted) {
		t.Fatalf("committed: %v", err)
	}
	if !e.m.LS.Index.HasCarrier(g0) {
		t.Fatal("a committed carrier dropped")
	}
	u := borgrec.Txid(h.Txs["grant-uncommitted"])
	if err := e.m.LS.OutputEvicted(ctx, &transaction.Outpoint{Txid: chainhash.Hash(u)}); err != nil {
		t.Fatal(err)
	}
	if e.m.LS.Index.HasCarrier(u) {
		t.Fatal("an evicted uncommitted carrier kept")
	}
}

// TestReplayPeerLacksToken: a peer that answers a token question with no
// output leaves a gap note; the walk never reads a nil transaction.
func TestReplayPeerLacksToken(t *testing.T) {
	h := vectors2.BuildHost()
	full := newEngine(t, h.B, nil, clock)
	feed(t, full, h, h.B)
	empty := newEngine(t, h.B, nil, clock)
	empty.m.LS.trees = trees{h: h}
	if err := empty.submit(h.Steps[0].BEEF); err != nil {
		t.Fatal(err)
	}
	asked := 0
	ask := func(ctx context.Context, q *lookup.LookupQuestion) (*lookup.LookupAnswer, error) {
		var m map[string]any
		_ = json.Unmarshal(q.Query, &m)
		if m["class"] == index.ClassToken {
			asked++
			return &lookup.LookupAnswer{Type: lookup.AnswerTypeOutputList}, nil
		}
		return full.ask(ctx, q)
	}
	ctx := context.Background()
	var cursor any
	for call := 0; call < 50; call++ {
		ans, err := empty.m.LS.Replay(ctx, &bmodule.ReplayRequest{Topic: topic, Peer: "sibling", Ask: ask, Cursor: cursor,
			Applied: func(_ context.Context, id chainhash.Hash) (bool, error) {
				empty.st.mu.Lock()
				defer empty.st.mu.Unlock()
				return empty.st.applied[id], nil
			}})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range ans.Objects {
			if err := empty.submit(o.BEEF); err != nil {
				t.Fatalf("call %d: %s %s: %v", call, o.Kind, o.Txid, err)
			}
		}
		cursor = ans.Cursor
		if ans.Done {
			break
		}
	}
	if asked == 0 {
		t.Fatal("no token question asked: the voided walk did not run")
	}
}
