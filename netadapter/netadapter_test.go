package netadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/nodeapi"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/nodespend"
	"github.com/lightwebinc/borg/reader"
)

var ctx = context.Background()

const hall = "example"

func tx(n byte, from ...*transaction.Transaction) *transaction.Transaction {
	t := transaction.NewTransaction()
	for _, f := range from {
		t.AddInput(&transaction.TransactionInput{SourceTXID: f.TxID(), SourceTxOutIndex: 0, UnlockingScript: &script.Script{}, SequenceNumber: 0xffffffff})
	}
	if len(from) == 0 {
		h := chainhash.Hash{n}
		t.AddInput(&transaction.TransactionInput{SourceTXID: &h, UnlockingScript: &script.Script{}, SequenceNumber: 0xffffffff})
	}
	t.AddOutput(&transaction.TransactionOutput{Satoshis: uint64(n) + 1, LockingScript: &script.Script{0x51}})
	return t
}

// proof is a one-transaction block's proof of txid at height.
func proof(txid chainhash.Hash, height uint32) *transaction.MerklePath {
	yes := true
	return transaction.NewMerklePath(height, [][]*transaction.PathElement{{{Offset: 0, Hash: &txid, Txid: &yes}}})
}

// headers hold a root (a one-transaction block's: the txid) per height.
type headers map[uint32]chainhash.Hash

func (h headers) IsValidRootForHeight(_ context.Context, root *chainhash.Hash, height uint32) (bool, error) {
	r, ok := h[height]
	return ok && r == *root, nil
}
func (h headers) CurrentHeight(context.Context) (uint32, error) { return 1000, nil }

// moving is headers with a tip the test moves.
type moving struct {
	headers
	tip uint32
}

func (m *moving) CurrentHeight(context.Context) (uint32, error) { return m.tip, nil }

// chain is a backend: what it holds, mined (with a proof) or not.
type chain struct {
	mined map[chainhash.Hash]uint32
	known map[chainhash.Hash]bool
	raw   map[chainhash.Hash][]byte
	err   error
	lie   bool // proofs at a height the headers do not hold
	asked atomic.Int32
}

func newChain() *chain {
	return &chain{mined: map[chainhash.Hash]uint32{}, known: map[chainhash.Hash]bool{}, raw: map[chainhash.Hash][]byte{}}
}

func (c *chain) Proof(_ context.Context, txid string) (*transaction.MerklePath, uint32, error) {
	c.asked.Add(1)
	if c.err != nil {
		return nil, 0, c.err
	}
	h, _ := chainhash.NewHashFromHex(txid)
	at, ok := c.mined[*h]
	if !ok {
		return nil, 0, nodeapi.ErrNotMined
	}
	if c.lie {
		at += 7
	}
	return proof(*h, at), at, nil
}

func (c *chain) Known(_ context.Context, txid string) (bool, error) {
	if c.err != nil {
		return false, c.err
	}
	h, _ := chainhash.NewHashFromHex(txid)
	_, m := c.mined[*h]
	return m || c.known[*h], nil
}

func (c *chain) TxRaw(_ context.Context, txid string) ([]byte, error) {
	if c.err != nil {
		return nil, c.err
	}
	h, _ := chainhash.NewHashFromHex(txid)
	if b, ok := c.raw[*h]; ok {
		return b, nil
	}
	return nil, nodeapi.ErrTxNotFound
}

type broadcaster struct {
	err   error
	hang  bool // answers only when its context ends
	calls atomic.Int32
}

func (b *broadcaster) Submit(ctx context.Context, _ *transaction.Transaction) error {
	b.calls.Add(1)
	if b.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return b.err
}

func rpcErr(code int, msg string) error {
	return fmt.Errorf("publish: sendrawtransaction: sendrawtransaction: rpc error %d: %s", code, msg)
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{nil, accepted},
		{rpcErr(-27, "transaction already in block chain"), accepted},
		{rpcErr(-26, "txn-already-known"), accepted},
		{rpcErr(-26, "mandatory-script-verify-flag-failed"), refused},
		{rpcErr(-22, "TX decode failed"), refused},
		{rpcErr(-26, "missing-inputs"), passing},
		{rpcErr(-26, "orphan transaction"), passing},
		{rpcErr(-25, "bad-txns-inputs-missingorspent"), passing},
		{rpcErr(-28, "loading block index"), passing},
		{rpcErr(-26, "txn-mempool-conflict"), passing},
		{rpcErr(-26, "mempool min fee not met"), passing},
		{rpcErr(-26, "min relay fee not met"), passing},
		{rpcErr(-26, "insufficient priority"), passing},
		{rpcErr(-26, "too-long-mempool-chain"), passing},
		{rpcErr(-26, "bad-txns-fee-outofrange"), refused},
		{rpcErr(-26, "bad-txns-fee-negative"), refused},
		{rpcErr(-26, "insufficient fee"), passing},
		{errors.New("dial tcp: connection refused"), passing},
	} {
		if got := classify(c.err); got != c.want {
			t.Errorf("%v: %d, want %d", c.err, got, c.want)
		}
	}
}

func TestBroadcast(t *testing.T) {
	x := tx(1)
	bad := rpcErr(-26, "mandatory-script-verify-flag-failed")
	down := errors.New("down")
	for _, c := range []struct {
		name    string
		errs    []error
		refused bool
		ok      bool
	}{
		{"one takes it", []error{bad, nil}, false, true},
		{"every one refuses", []error{bad, rpcErr(-22, "decode")}, true, false},
		{"one refuses, one down", []error{bad, down}, false, false},
	} {
		n := &Net{}
		var bs []*broadcaster
		for _, e := range c.errs {
			b := &broadcaster{err: e}
			bs = append(bs, b)
			n.Broadcasters = append(n.Broadcasters, b)
		}
		err := n.Broadcast(ctx, x)
		if (err == nil) != c.ok || errors.Is(err, engine2.ErrRefused) != c.refused {
			t.Errorf("%s: %v", c.name, err)
		}
		for i, b := range bs {
			if b.calls.Load() != 1 {
				t.Errorf("%s: node %d asked %d times", c.name, i, b.calls.Load())
			}
		}
	}
	// every node, at once, each bounded: a hung node costs its timeout,
	// not the broadcast, and the one that takes it after it still counts
	hung := &broadcaster{hang: true}
	n := &Net{Broadcasters: []Broadcaster{hung, &broadcaster{}, &broadcaster{hang: true}}, Timeout: 50 * time.Millisecond}
	start := time.Now()
	if err := n.Broadcast(ctx, x); err != nil {
		t.Fatalf("one takes it, two hang: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("not in parallel, or no timeout: %v", d)
	}
	n.Broadcasters = []Broadcaster{hung}
	if err := n.Broadcast(ctx, x); err == nil || errors.Is(err, engine2.ErrRefused) {
		t.Fatalf("a timeout is passing: %v", err)
	}
	if err := (&Net{}).Broadcast(ctx, x); !errors.Is(err, ErrNoSource) {
		t.Fatalf("no broadcaster: %v", err)
	}
}

func TestStatus(t *testing.T) {
	x := tx(2)
	id := *x.TxID()
	a, b := newChain(), newChain()
	hd := headers{500: id}
	n := &Net{Headers: hd, Proofs: []nodeapi.ProofSource{a, b}, Known: []nodeapi.KnownSource{a, b}}

	if st, err := n.Status(ctx, id); err != nil || st.Known || st.Mined {
		t.Fatalf("unknown: %+v %v", st, err)
	}
	b.known[id] = true
	if st, err := n.Status(ctx, id); err != nil || !st.Known || st.Mined {
		t.Fatalf("known by one: %+v %v", st, err)
	}
	// a proof the headers do not hold is no proof; the honest one wins
	a.mined[id], a.lie = 500, true
	if st, _ := n.Status(ctx, id); st.Mined {
		t.Fatal("mined on a proof the headers refuse")
	}
	b.mined[id] = 500
	if st, err := n.Status(ctx, id); err != nil || !st.Mined || st.Height != 500 {
		t.Fatalf("mined: %+v %v", st, err)
	}
	// no source answers at all: an error, never "unknown"
	a.err, b.err = errors.New("down"), errors.New("down")
	if _, err := n.Status(ctx, id); err == nil {
		t.Fatal("every source down, and an answer")
	}
	// one answers not known, one down: not known
	a.err, b.err = nil, errors.New("down")
	delete(a.mined, id)
	if st, err := n.Status(ctx, id); err != nil || st.Known {
		t.Fatalf("one down: %+v %v", st, err)
	}
}

func TestTransaction(t *testing.T) {
	x, y := tx(3), tx(4)
	a, b := newChain(), newChain()
	n := &Net{Tx: []nodeapi.TxSource{a, b}}
	if got, err := n.Transaction(ctx, *x.TxID()); err != nil || got != nil {
		t.Fatalf("held by none: %v %v", got, err)
	}
	a.raw[*x.TxID()] = y.Bytes() // a liar
	b.raw[*x.TxID()] = x.Bytes()
	got, err := n.Transaction(ctx, *x.TxID())
	if err != nil || got == nil || !got.TxID().IsEqual(x.TxID()) {
		t.Fatalf("held: %v %v", got, err)
	}
}

// spender is a reader.Spends answering one outpoint.
type spender struct {
	a   reader.Spend
	err error
}

func (s spender) Spend(context.Context, [borgrec.OriginLen]byte) (reader.Spend, error) {
	return s.a, s.err
}

func TestSpentBy(t *testing.T) {
	parent := tx(5)
	by := tx(6, parent)
	id := *by.TxID()
	hd := headers{700: id}
	mined := func(h uint32) reader.Spend {
		c, _ := transaction.NewTransactionFromBytes(by.Bytes())
		c.MerklePath = proof(id, h)
		return reader.Spend{Spent: true, Txid: [32]byte(id), By: c}
	}
	for _, c := range []struct {
		name  string
		ss    nodespend.Spenders
		spent bool
		err   bool
	}{
		{"proven", nodespend.Spenders{spender{a: mined(700)}}, true, false},
		{"named without its transaction", nodespend.Spenders{spender{a: reader.Spend{Spent: true, Txid: [32]byte(id)}}}, false, true},
		{"unmined spend", nodespend.Spenders{spender{a: reader.Spend{AsOfHeight: 9, Pending: true}}}, false, false},
		{"a proof the headers refuse", nodespend.Spenders{spender{a: mined(701)}}, false, true},
		{"one liar, one honest", nodespend.Spenders{spender{a: reader.Spend{Spent: true, Txid: [32]byte{9}}}, spender{a: mined(700)}}, true, false},
		{"unspent", nodespend.Spenders{spender{a: reader.Spend{AsOfHeight: 9}}}, false, false},
	} {
		n := &Net{Headers: hd, Spends: c.ss}
		got, spent, err := n.SpentBy(ctx, *parent.TxID(), 0)
		if spent != c.spent || (err != nil) != c.err || (spent && got != id) {
			t.Errorf("%s: %s %v %v", c.name, got, spent, err)
		}
	}
	if _, _, err := (&Net{Headers: hd}).SpentBy(ctx, *parent.TxID(), 0); !errors.Is(err, ErrNoSource) {
		t.Fatalf("no source: %v", err)
	}
}

// host is a fake overlay host's /submit: it admits or not, or fails
// with status and body.
type host struct {
	admit  bool
	status int
	body   string
	got    atomic.Int32
	beef   atomic.Value
}

func (h *host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.got.Add(1)
	b, _ := io.ReadAll(r.Body)
	h.beef.Store(b)
	if h.status != 0 {
		w.WriteHeader(h.status)
		_, _ = io.WriteString(w, h.body)
		return
	}
	var topics []string
	_ = json.Unmarshal([]byte(r.Header.Get("X-Topics")), &topics)
	s := hostclient.Steak{}
	for _, tp := range topics {
		e := s[tp]
		if h.admit {
			e.OutputsToAdmit = []uint32{0}
		}
		s[tp] = e
	}
	_ = json.NewEncoder(w).Encode(s)
}

func hosts(t *testing.T, hs ...*host) []*hostclient.Client {
	var out []*hostclient.Client
	for _, h := range hs {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		out = append(out, &hostclient.Client{Base: srv.URL})
	}
	return out
}

// holds stubs held: the hosts whose URL it names hold everything.
func holds(t *testing.T, hold func(base string) bool) {
	old := held
	held = func(_ context.Context, c *hostclient.Client, _ string, _ *transaction.Transaction, _ []*transaction.Transaction) (bool, error) {
		return hold(c.Base), nil
	}
	t.Cleanup(func() { held = old })
}

func TestSubmit(t *testing.T) {
	src := tx(7)
	x := tx(8, src)
	refusal := &host{status: 400, body: `{"error":"refused: borg: refused, step: borgrec: step does not follow its parent"}`}
	missing := &host{status: 400, body: `{"error":"malformed: BEEF: missing previous transaction for 00"}`}
	for _, c := range []struct {
		name    string
		hs      []*host
		hold    bool // an empty answer is a duplicate
		ok      bool
		refused bool
	}{
		{"two admit", []*host{{admit: true}, {admit: true}}, false, true, false},
		{"one admits, one not yet", []*host{{admit: true}, {}}, false, false, false},
		{"none admits, none holds: not yet, never refused", []*host{{}, {}, {}}, false, false, false},
		{"none admits, all hold it: a duplicate", []*host{{}, {}}, true, true, false},
		{"one admits, one holds", []*host{{admit: true}, {}}, true, true, false},
		{"two refuse", []*host{refusal, refusal}, false, false, true},
		{"one refuses, one admits", []*host{refusal, {admit: true}}, false, false, false},
		{"one refuses, one down", []*host{refusal, {status: 500}}, false, false, false},
		{"two name a missing piece", []*host{missing, missing}, false, false, false},
		{"two rate-limit a refusal's words", []*host{{status: 429, body: refusal.body}, {status: 429, body: refusal.body}}, false, false, false},
		{"two refuse with 422", []*host{{status: 422, body: refusal.body}, {status: 422, body: refusal.body}}, false, false, true},
		{"two down", []*host{{status: 500}, {status: 503}}, false, false, false},
		{"one admits, one down", []*host{{admit: true}, {status: 500}}, false, false, false},
	} {
		for _, h := range c.hs {
			h.got.Store(0)
		}
		holds(t, func(string) bool { return c.hold })
		n := &Net{Hosts: hosts(t, c.hs...)}
		err := n.Submit(ctx, hall, x, src)
		if (err == nil) != c.ok || errors.Is(err, engine2.ErrRefused) != c.refused {
			t.Errorf("%s: %v", c.name, err)
		}
		for i, h := range c.hs {
			if h.got.Load() < 1 {
				t.Errorf("%s: host %d not asked", c.name, i)
			}
		}
	}
	if err := (&Net{}).Submit(ctx, hall, x); !errors.Is(err, ErrNoSource) {
		t.Fatalf("no hosts: %v", err)
	}
}

func hostErr(status int, msg string) error {
	return fmt.Errorf(`%w: h: status %d: {"error":%q}`, hostclient.ErrHost, status, msg)
}

func TestHostRefused(t *testing.T) {
	step := "refused: borg: refused, step: borgrec: step does not follow its parent"
	for _, c := range []struct {
		err  error
		want bool
	}{
		{hostErr(400, step), true},
		{hostErr(422, step), true},
		{hostErr(400, "refused: borg: refused, missing: borgrec: field hall is missing"), true},
		{hostErr(400, "refused: borg: refused, mineable: borgrec: carrier could be mined"), true},
		{hostErr(400, "refused: SPV refused (script): script failed"), true},
		// the module's not-the-bytes reasons, and the engine's own
		{hostErr(400, "refused: borg: refused, beef: chaintoken: BEEF is not exactly what the object needs"), false},
		{hostErr(400, "refused: borg: refused, unmined: not final"), false},
		{hostErr(400, "refused: SPV refused (structure): missing source transaction"), false},
		{hostErr(400, "refused: SPV refused (merkle): root"), false},
		{hostErr(400, "malformed: BEEF: missing previous transaction for 00"), false},
		{hostErr(400, "refused: fee below the floor"), false},
		{hostErr(503, "pending: borg: not yet, cap: full"), false},
		// statuses the module never refuses with
		{hostErr(429, step), false},
		{hostErr(408, step), false},
		{hostErr(413, step), false},
		{hostErr(401, step), false},
		{hostErr(402, step), false},
		{hostErr(403, step), false},
		{hostErr(500, step), false},
		{errors.New(`status 400: {"error":"refused: borg: refused, step: x"}`), false},
		{fmt.Errorf("%w: h: no status", hostclient.ErrHost), false},
	} {
		if got := hostRefused(c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}

func TestOurs(t *testing.T) {
	a, b := tx(20), tx(21)
	if !ours(&hostclient.Output{Tx: a}, a) {
		t.Fatal("the same bytes")
	}
	if ours(&hostclient.Output{Tx: b}, a) || ours(nil, a) || ours(&hostclient.Output{}, a) {
		t.Fatal("other bytes, or none, held as ours")
	}
}

// TestKnownClocksBounded: past MaxClocks the oldest clock goes.
func TestKnownClocksBounded(t *testing.T) {
	a := newChain()
	hd := &moving{headers: headers{}, tip: 1}
	n := &Net{Headers: hd, Proofs: []nodeapi.ProofSource{a}, Known: []nodeapi.KnownSource{a}}
	first := chainhash.Hash{0xff}
	a.known[first] = true
	if _, err := n.Status(ctx, first); err != nil {
		t.Fatal(err)
	}
	hd.tip = 2
	for i := 0; i < MaxClocks; i++ {
		id := chainhash.Hash{byte(i), byte(i >> 8), 1}
		a.known[id] = true
		if _, err := n.Status(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if len(n.since) != MaxClocks {
		t.Fatalf("%d clocks", len(n.since))
	}
	if _, ok := n.since[first]; ok {
		t.Fatal("the oldest clock kept")
	}
}

// TestStatusKnownExpires: known on a source's word alone lasts KnownFor
// blocks from when first seen; a broadcast taken restarts it.
func TestStatusKnownExpires(t *testing.T) {
	x := tx(11)
	id := *x.TxID()
	a := newChain()
	a.known[id] = true
	hd := &moving{headers: headers{}, tip: 100}
	n := &Net{Headers: hd, Proofs: []nodeapi.ProofSource{a}, Known: []nodeapi.KnownSource{a}, KnownFor: 3,
		Broadcasters: []Broadcaster{&broadcaster{}}}
	known := func() bool {
		st, err := n.Status(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return st.Known
	}
	if !known() {
		t.Fatal("first seen")
	}
	hd.tip = 102
	if !known() {
		t.Fatal("within KnownFor")
	}
	hd.tip = 103
	if known() {
		t.Fatal("past KnownFor and still known")
	}
	if err := n.Broadcast(ctx, x); err != nil {
		t.Fatal(err)
	}
	if !known() {
		t.Fatal("a broadcast taken does not restart the clock")
	}
	hd.tip = 105
	if !known() {
		t.Fatal("the restarted clock ran out early")
	}
	// the default
	n.KnownFor = 0
	hd.tip = 103 + DefaultKnownFor
	if known() {
		t.Fatal("past DefaultKnownFor")
	}
}

// TestSubmitBEEF: the hosts get the transaction with its source, the
// source with its proof when mined.
func TestSubmitBEEF(t *testing.T) {
	src := tx(9)
	x := tx(10, src)
	h1, h2 := &host{admit: true}, &host{admit: true}
	a := newChain()
	a.mined[*src.TxID()] = 300
	n := &Net{Hosts: hosts(t, h1, h2), Proofs: []nodeapi.ProofSource{a}, Headers: headers{300: *src.TxID(), 301: *x.TxID()}}
	if err := n.Submit(ctx, hall, x, src, src); err != nil {
		t.Fatal(err)
	}
	if a.asked.Load() != 2 {
		t.Fatalf("%d proof lookups for two txids", a.asked.Load())
	}
	if b, _ := transaction.NewBeefFromBytes(h1.beef.Load().([]byte)); b.FindTransaction(x.TxID().String()).MerklePath != nil {
		t.Fatal("an unmined transaction with a proof")
	}
	// mined: its own proof, and its source still with it
	a.mined[*x.TxID()] = 301
	if err := n.Submit(ctx, hall, x, src); err != nil {
		t.Fatal(err)
	}
	mb, err := transaction.NewBeefFromBytes(h1.beef.Load().([]byte))
	if err != nil {
		t.Fatal(err)
	}
	if own := mb.FindTransaction(x.TxID().String()); own == nil || own.MerklePath == nil || own.MerklePath.BlockHeight != 301 {
		t.Fatal("a mined transaction without its own proof")
	}
	if mb.FindTransaction(src.TxID().String()) == nil {
		t.Fatal("a mined transaction without its source")
	}
	b, err := transaction.NewBeefFromBytes(h1.beef.Load().([]byte))
	if err != nil {
		t.Fatal(err)
	}
	got := b.FindTransaction(src.TxID().String())
	if b.FindTransaction(x.TxID().String()) == nil || got == nil || got.MerklePath == nil || got.MerklePath.BlockHeight != 300 {
		t.Fatalf("beef %+v", b)
	}
	if x.Inputs[0].SourceTransaction != nil {
		t.Fatal("the caller's transaction was changed")
	}
}
