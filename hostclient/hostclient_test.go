package hostclient_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/hostset"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/internal/readertest"
	"github.com/lightwebinc/borg/reader"
)

var ctx = context.Background()

// fake is an ls_borg host over a list of tokens (the canonical path, in
// order) and carriers, answering as the Go module does: hydrated BEEF and
// the context, "more" on a path page cut short.
type fake struct {
	t        *testing.T
	path     []*transaction.Transaction
	voided   []*transaction.Transaction
	carriers map[[32]byte]*transaction.Transaction
	asked    []hostclient.Question
	refuse   bool
	noMore   bool
	page     int
	submits  [][]byte
	origins  []string
}

type out struct {
	Beef        []byte `json:"beef"`
	OutputIndex uint32 `json:"outputIndex"`
	Context     []byte `json:"context"`
}

func beefOf(t *testing.T, tx *transaction.Transaction) []byte {
	t.Helper()
	b := transaction.NewBeefV2()
	if _, err := b.MergeTransaction(tx); err != nil {
		t.Fatal(err)
	}
	out, err := b.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/submit" {
		b, _ := io.ReadAll(r.Body)
		f.submits = append(f.submits, b)
		_, _ = w.Write([]byte(`{"` + "tm_borg_x" + `":{"outputsToAdmit":[0],"coinsToRetain":[],"coinsRemoved":[]}}`))
		return
	}
	var q struct {
		Service string              `json:"service"`
		Query   hostclient.Question `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.Service != borgrec.LookupService {
		http.Error(w, "bad question", 400)
		return
	}
	f.asked = append(f.asked, q.Query)
	if f.refuse {
		http.Error(w, "this host does not carry hall", 400)
		return
	}
	if q.Query.Class == hostclient.ClassOrigins {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "freeform", "result": map[string]any{"origins": f.origins}})
		return
	}
	var outs []out
	add := func(tx *transaction.Transaction, c map[string]any) {
		cj, _ := json.Marshal(c)
		outs = append(outs, out{Beef: beefOf(f.t, tx), Context: cj})
	}
	switch q.Query.Class {
	case hostclient.ClassPath:
		start := 0
		if q.Query.Token != "" {
			start = -1
			for i, tx := range f.path {
				id := borgrec.Txid(tx)
				if hex.EncodeToString(id[:]) == q.Query.Token {
					start = i
				}
			}
		}
		limit := q.Query.Limit
		if f.page > 0 {
			limit = f.page
		}
		if start >= 0 {
			end := min(start+limit, len(f.path))
			for i := start; i < end; i++ {
				c := map[string]any{"seq": i}
				if i == end-1 && end < len(f.path) && !f.noMore {
					c["more"] = true
				}
				add(f.path[i], c)
			}
		}
	case hostclient.ClassToken:
		for _, tx := range append(append([]*transaction.Transaction{}, f.path...), f.voided...) {
			id := borgrec.Txid(tx)
			if hex.EncodeToString(id[:]) == q.Query.Token {
				add(tx, map[string]any{"status": "ok"})
			}
		}
	case hostclient.ClassCarrier:
		for c, tx := range f.carriers {
			if hex.EncodeToString(c[:]) == q.Query.Commitment {
				add(tx, map[string]any{"kind": "grant"})
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "output-list", "outputs": outs})
}

func setup(t *testing.T) (*readertest.Fixture, *fake, *httptest.Server) {
	t.Helper()
	fx := readertest.NewFixture()
	fx.A.Step(readertest.Dev, nil, nil)
	fx.A.Step(readertest.Dev, nil, nil)
	// The world's copies, which carry their proofs.
	var ids [][32]byte
	for _, tx := range fx.A.Tx {
		ids = append(ids, borgrec.Txid(tx))
	}
	mined, err := fx.W.Host().Transactions(ctx, ids)
	if err != nil || len(mined) != len(ids) {
		t.Fatalf("world: %v", err)
	}
	f := &fake{t: t, path: mined, carriers: map[[32]byte]*transaction.Transaction{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return fx, f, srv
}

func client(srv *httptest.Server) *hostclient.Client {
	return &hostclient.Client{Base: srv.URL}
}

func TestChainPages(t *testing.T) {
	fx, f, srv := setup(t)
	c := client(srv)
	// A page of one cannot advance (each page starts with the last token
	// of the one before), so pages of two and more.
	for _, page := range []int{0, 2, 3} {
		for _, noMore := range []bool{false, true} {
			f.page, f.noMore, f.asked = page, noMore, nil
			if page == 0 && noMore {
				continue
			}
			txs, err := c.Chain(ctx, fx.A.Hall, fx.A.Origin)
			if err != nil {
				t.Fatal(err)
			}
			// Without "more", a page shorter than the bound is the last:
			// the rest is asked by txid. With it, every page is read.
			want := len(fx.A.Tx)
			if noMore {
				want = page
			}
			if len(txs) != want {
				t.Fatalf("page %d more %v: %d of %d", page, !noMore, len(txs), want)
			}
			for i, tx := range txs {
				if borgrec.Txid(tx) != borgrec.Txid(fx.A.Tx[i]) || tx.MerklePath == nil {
					t.Fatalf("page %d: token %d", page, i)
				}
			}
		}
	}
}

func TestTransactions(t *testing.T) {
	fx, f, srv := setup(t)
	voided := f.path[0]
	f.path = f.path[1:]
	f.voided = []*transaction.Transaction{voided}
	h := client(srv).ForHall(fx.A.Hall)
	var missing [32]byte
	txs, err := h.Transactions(ctx, [][32]byte{borgrec.Txid(voided), missing, fx.A.Tip()})
	if err != nil || len(txs) != 2 || borgrec.Txid(txs[0]) != borgrec.Txid(voided) || borgrec.Txid(txs[1]) != fx.A.Tip() {
		t.Fatalf("got %d %v", len(txs), err)
	}
	if f.asked[0].Class != hostclient.ClassToken || f.asked[0].Hall != fx.A.Hall || f.asked[0].Origin != "" {
		t.Fatalf("asked %+v", f.asked[0])
	}
}

func TestRefused(t *testing.T) {
	fx, f, srv := setup(t)
	f.refuse = true
	if _, err := client(srv).Chain(ctx, fx.A.Hall, fx.A.Origin); !errors.Is(err, hostclient.ErrHost) {
		t.Fatalf("got %v", err)
	}
}

// A reader over the client answers what the in-memory host answers.
func TestReaderOverClient(t *testing.T) {
	fx, f, srv := setup(t)
	_ = f
	r := &reader.Reader{Hosts: []reader.Host{client(srv).ForHall(fx.A.Hall)}, Spends: fx.W.Spends(), Headers: fx.W.Headers()}
	o, err := r.Read(ctx, fx.A.Hall, fx.A.Origin)
	if err != nil || o.Walk.Tip != fx.A.Tip() {
		t.Fatalf("read: %v", err)
	}
}

func TestHosts(t *testing.T) {
	if _, err := hostclient.Hosts("h", []string{"https://a.example"}, hostclient.Options{}); !errors.Is(err, hostclient.ErrFewHosts) {
		t.Fatalf("one host: %v", err)
	}
	if _, err := hostclient.Hosts("h", []string{"https://a.example", "https://A.example/"}, hostclient.Options{}); !errors.Is(err, hostclient.ErrFewHosts) {
		t.Fatalf("one host twice: %v", err)
	}
	hs, err := hostclient.Hosts("h", []string{"https://a.example", "https://b.example"}, hostclient.Options{})
	if err != nil || len(hs) != 2 {
		t.Fatalf("two: %v", err)
	}
	if hs, err := hostclient.Hosts("h", []string{"https://a.example"}, hostclient.Options{Min: 1}); err != nil || len(hs) != 1 {
		t.Fatalf("one allowed: %v", err)
	}
}

func TestSubmit(t *testing.T) {
	fx, f, srv := setup(t)
	s, err := client(srv).Submit(ctx, []string{"tm_borg_x"}, beefOf(t, fx.A.Tx[0]))
	if err != nil || len(f.submits) != 1 || len(s["tm_borg_x"].OutputsToAdmit) != 1 {
		t.Fatalf("got %v %v", s, err)
	}
}

// A carrier comes with its funding tree as its input's source, and the
// reader takes it: the client hands over what the BEEF hydrates.
func TestCarrier(t *testing.T) {
	fx, f, srv := setup(t)
	e := fx.E["grant/alice"]
	tx, err := fx.W.Host().Carrier(ctx, fx.A.Hall, fx.A.Origin, e.Commitment)
	if err != nil || tx == nil {
		t.Fatal("world carrier")
	}
	f.carriers[e.Commitment] = tx
	c := client(srv)
	got, err := c.Carrier(ctx, fx.A.Hall, fx.A.Origin, e.Commitment)
	if err != nil || got == nil || got.Inputs[0].SourceTransaction == nil {
		t.Fatalf("carrier: %v", err)
	}
	if _, err := borgrec.CheckCarrierTx(got, got.Inputs[0].SourceTransaction); err != nil {
		t.Fatalf("check: %v", err)
	}
	if got, err := c.Carrier(ctx, fx.A.Hall, fx.A.Origin, [32]byte{1}); err != nil || got != nil {
		t.Fatalf("none: %v", err)
	}
}

// Origins is the union over hosts, and needs the plurality to answer.
func TestOriginsOf(t *testing.T) {
	_, f1, s1 := setup(t)
	_, f2, s2 := setup(t)
	a, b, c := strings.Repeat("aa", 36), strings.Repeat("bb", 36), strings.Repeat("cc", 36)
	f1.origins = []string{b, a}
	f2.origins = []string{c, b}
	cs := []*hostclient.Client{client(s1), client(s2)}
	got, err := hostclient.OriginsOf(ctx, cs, "h", []byte{2}, hostclient.Options{})
	if err != nil || len(got) != 3 || got[0][0] != 0xaa || got[2][0] != 0xcc {
		t.Fatalf("got %x %v", got, err)
	}
	if f1.asked[0].Class != hostclient.ClassOrigins || f1.asked[0].Key != "02" || f1.asked[0].Origin != "" {
		t.Fatalf("asked %+v", f1.asked[0])
	}
	f2.refuse = true
	if _, err := hostclient.OriginsOf(ctx, cs, "h", []byte{2}, hostclient.Options{}); !errors.Is(err, hostclient.ErrFewHosts) {
		t.Fatalf("one of two answered: %v", err)
	}
	if got, err := hostclient.OriginsOf(ctx, cs, "h", []byte{2}, hostclient.Options{Min: 1}); err != nil || len(got) != 2 {
		t.Fatalf("one allowed: %v", err)
	}
	f1.origins = []string{"aa"}
	if _, err := client(s1).Origins(ctx, "h", []byte{2}); !errors.Is(err, hostclient.ErrAnswer) {
		t.Fatalf("a short origin: %v", err)
	}
	f1.origins = []string{"zz"}
	if _, err := client(s1).Origins(ctx, "h", []byte{2}); !errors.Is(err, hostclient.ErrAnswer) {
		t.Fatalf("a bad origin: %v", err)
	}
}

// A host that says "more" and repeats itself is asked once more, not
// until the page bound.
func TestChainNoProgress(t *testing.T) {
	fx, f, srv := setup(t)
	f.page = 1
	txs, err := client(srv).Chain(ctx, fx.A.Hall, fx.A.Origin)
	if err != nil || len(txs) != 1 || len(f.asked) != 2 {
		t.Fatalf("got %d tokens, %d questions, %v", len(txs), len(f.asked), err)
	}
}

// One host spelled several ways counts once, for Clients and OriginsOf.
func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"HTTPS://Host.Example.:443/":  "https://host.example",
		"http://host.example:80":      "http://host.example",
		"http://host.example:8080/x/": "http://host.example:8080/x",
		" https://[2001:DB8::1]:443 ": "https://[2001:db8::1]",
	} {
		if got, err := hostclient.Normalize(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"ftp://h", "host.example", "https://", "https://u@h", "https://h?q=1", "%zz"} {
		if _, err := hostclient.Normalize(bad); err == nil {
			t.Errorf("%q normalized", bad)
		}
	}
	if _, err := hostclient.Clients([]string{"https://a.example", "HTTPS://A.example.:443/"}, hostclient.Options{}); !errors.Is(err, hostclient.ErrFewHosts) {
		t.Fatalf("one host twice: %v", err)
	}
	if _, err := hostclient.Clients([]string{"https://a.example", "ftp://b"}, hostclient.Options{}); err == nil {
		t.Fatal("a bad base taken")
	}
	_, f, s := setup(t)
	f.origins = []string{strings.Repeat("aa", 36)}
	u := strings.Replace(s.URL, "http://", "HTTP://", 1) + "/"
	cs := []*hostclient.Client{client(s), {Base: u}}
	if _, err := hostclient.OriginsOf(ctx, cs, "h", []byte{2}, hostclient.Options{}); !errors.Is(err, hostclient.ErrFewHosts) || len(f.asked) != 1 {
		t.Fatalf("one host twice: %v, asked %d", err, len(f.asked))
	}
}

// A host that answers malformed is dropped, not fatal: the others' union
// stands while Min is met. An answer over MaxOrigins is malformed.
func TestOriginsOfMalformedHost(t *testing.T) {
	_, f1, s1 := setup(t)
	_, f2, s2 := setup(t)
	_, f3, s3 := setup(t)
	a := strings.Repeat("aa", 36)
	f1.origins, f2.origins = []string{a}, []string{a}
	f3.origins = []string{"zz"}
	cs := []*hostclient.Client{client(s1), client(s3), client(s2)}
	if got, err := hostclient.OriginsOf(ctx, cs, "h", []byte{2}, hostclient.Options{}); err != nil || len(got) != 1 {
		t.Fatalf("got %x %v", got, err)
	}
	f3.origins = make([]string, hostclient.MaxOrigins+1)
	for i := range f3.origins {
		f3.origins[i] = a
	}
	if _, err := client(s3).Origins(ctx, "h", []byte{2}); !errors.Is(err, hostclient.ErrAnswer) {
		t.Fatalf("over MaxOrigins: %v", err)
	}
	if _, err := hostclient.OriginsOf(ctx, cs[1:], "h", []byte{2}, hostclient.Options{}); !errors.Is(err, hostclient.ErrFewHosts) {
		t.Fatalf("one good of two: %v", err)
	}
}

// MaxAnswer bounds an answer even when HTTP is set, and one request
// client serves every question.
func TestMaxAnswerWithHTTP(t *testing.T) {
	fx, _, srv := setup(t)
	c := &hostclient.Client{Base: srv.URL, HTTP: &hostset.Client{MaxBody: 1 << 30}, MaxAnswer: 64}
	if _, err := c.Chain(ctx, fx.A.Hall, fx.A.Origin); err == nil {
		t.Fatal("an answer over MaxAnswer was read")
	}
	c = &hostclient.Client{Base: srv.URL, HTTP: &hostset.Client{MaxBody: 64}}
	if _, err := c.Chain(ctx, fx.A.Hall, fx.A.Origin); err == nil {
		t.Fatal("an answer over HTTP's MaxBody was read")
	}
	c = &hostclient.Client{Base: srv.URL, HTTP: &hostset.Client{}}
	if txs, err := c.Chain(ctx, fx.A.Hall, fx.A.Origin); err != nil || len(txs) == 0 {
		t.Fatalf("default bound: %d %v", len(txs), err)
	}
}

// When no replica answers, Ask is an error, never an empty answer.
func TestAskNoReplica(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	if _, err := (&hostclient.Client{Base: srv.URL}).Ask(ctx, hostclient.Question{Class: hostclient.ClassOrg, Hall: "h"}); err == nil {
		t.Fatal("no replica, no error")
	}
}
