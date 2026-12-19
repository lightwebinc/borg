// Package hostclient asks overlay hosts the ls_borg questions of version 2
// (docs/host.md, "Questions and answers") over HTTP, and submits to them.
//
// A Client is one host; bound to a hall (ForHall) it fills reader.Host, so a reader asks it for
// transactions and carriers and verifies every answer against its own
// headers. A Client trusts nothing it is answered and checks nothing
// either: it parses, bounds and hands over. Verification is the reader's.
//
// Plurality: a reader is only as good as the set of hosts it asks, since a
// host that withholds a token can only be covered by another that answers
// it. Hosts builds the reader's host list from several independent bases
// and refuses fewer than MinHosts unless the caller says it accepts one.
package hostclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/guard"
	"github.com/lightwebinc/bcommon/hostset"
	"github.com/lightwebinc/bcommon/lookup"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/reader"
)

// The lookup classes this client asks (index.Class*: the same strings).
const (
	ClassOrg     = "org"
	ClassPath    = "path"
	ClassCarrier = "carrier"
	ClassGroup   = "group"
	ClassToken   = "token"
	ClassOrigins = "origins"
)

// Bounds.
const (
	// MaxPath is the host's page bound for path.
	MaxPath = 256
	// MaxPages bounds the pages one Chain reads from one host: past it
	// the walk asks by txid.
	MaxPages = 64
	// MaxObject bounds one answered BEEF.
	MaxObject = 1 << 20
	// DefaultMaxAnswer bounds one answer's bytes.
	DefaultMaxAnswer = 16 << 20
	// MaxOutputs bounds the outputs of one answer.
	MaxOutputs = 1024
	// MaxContext bounds one output's context bytes.
	MaxContext = 64 << 10
	// MaxChain bounds the BEEF bytes one Chain reads across its pages.
	MaxChain = 64 << 20
	// MinHosts is the fewest independent hosts Hosts accepts by default.
	MinHosts = 2
)

// Errors.
var (
	// ErrHost is a host that refused a question: its words travel with it.
	ErrHost = errors.New("hostclient: the host refused")
	// ErrAnswer is an answer that breaks its form.
	ErrAnswer = errors.New("hostclient: the answer breaks its form")
	// ErrFewHosts is a host list below the plurality the caller asked for.
	ErrFewHosts = errors.New("hostclient: fewer independent hosts than required")
)

// Client is one overlay host, by its base URL (scheme, name, port).
type Client struct {
	Base string
	// HTTP is the request client: its Policy, Timeout and Source choose
	// among the replicas behind Base. Nil is a hostset.Client with
	// PolicyFirst and the default timeout. It is read once, on the first
	// question: the Client asks through its own copy of it.
	HTTP *hostset.Client
	// MaxAnswer bounds one answer's bytes, whatever HTTP's MaxBody says;
	// zero is DefaultMaxAnswer.
	MaxAnswer int64

	once sync.Once
	http *hostset.Client
}

// hs is the Client's one request client: HTTP's settings, with MaxBody
// no more than MaxAnswer.
func (c *Client) hs() *hostset.Client {
	c.once.Do(func() {
		n := c.MaxAnswer
		if n <= 0 {
			n = DefaultMaxAnswer
		}
		h := &hostset.Client{MaxBody: n}
		if c.HTTP != nil {
			h.Source, h.Policy, h.Quorum, h.HTTP, h.Timeout = c.HTTP.Source, c.HTTP.Policy, c.HTTP.Quorum, c.HTTP.HTTP, c.HTTP.Timeout
			if c.HTTP.MaxBody > 0 && c.HTTP.MaxBody < n {
				h.MaxBody = c.HTTP.MaxBody
			}
		}
		c.http = h
	})
	return c.http
}

// Question is one ls_borg question. Empty fields are left out, as the host
// refuses a field its class does not take.
type Question struct {
	Class      string `json:"class"`
	Hall       string `json:"hall"`
	Origin     string `json:"origin,omitempty"`
	Commitment string `json:"commitment,omitempty"`
	Group      string `json:"group,omitempty"`
	Token      string `json:"token,omitempty"`
	Key        string `json:"key,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// Output is one answered output: its subject transaction, parsed from the
// BEEF with its ancestry and proofs hydrated, and the host's context.
type Output struct {
	Tx      *transaction.Transaction
	Txid    [32]byte
	Vout    uint32
	Context map[string]any
	// Size is the answered BEEF's bytes.
	Size int
}

// Ask asks the host one question with an output-list answer.
func (c *Client) Ask(ctx context.Context, q Question) ([]Output, error) {
	res, err := lookup.Query(ctx, c.hs(), c.Base, lookup.Question{Service: borgrec.LookupService, Query: q})
	if err != nil {
		if strings.Contains(err.Error(), "answered status 4") {
			return nil, fmt.Errorf("%w: %s: %v", ErrHost, c.Base, err)
		}
		return nil, fmt.Errorf("hostclient: %s: %w", c.Base, err)
	}
	// One answer per base: hostset's policy picked the replica.
	if len(res) == 0 {
		return nil, fmt.Errorf("hostclient: %s: no host answered", c.Base)
	}
	if len(res[0].Answer.Outputs) > MaxOutputs {
		return nil, fmt.Errorf("%w: %s: %d outputs, over %d", ErrAnswer, c.Base, len(res[0].Answer.Outputs), MaxOutputs)
	}
	var out []Output
	for _, o := range res[0].Answer.Outputs {
		p, err := parseOutput(o)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrAnswer, c.Base, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func parseOutput(o lookup.Output) (Output, error) {
	_, tx, _, err := guard.ParseBEEF(o.Beef, MaxObject)
	if err != nil {
		return Output{}, err
	}
	if tx == nil {
		return Output{}, errors.New("a BEEF with no subject")
	}
	p := Output{Tx: tx, Txid: borgrec.Txid(tx), Vout: o.OutputIndex, Size: len(o.Beef)}
	if len(o.Context) > MaxContext {
		return Output{}, fmt.Errorf("context of %d bytes, over %d", len(o.Context), MaxContext)
	}
	if len(o.Context) > 0 {
		if err := json.Unmarshal(o.Context, &p.Context); err != nil {
			return Output{}, fmt.Errorf("context: %v", err)
		}
	}
	return p, nil
}

func hx(b []byte) string { return hex.EncodeToString(b) }

// Chain answers, for reader.Host, from the path class, page by page: the
// canonical path, which is only a hint (voided tokens are asked by txid).
// It reads at most MaxPages pages and MaxChain bytes: what it has read by
// then is answered, and the walk asks the rest by txid.
func (c *Client) Chain(ctx context.Context, hall string, origin [borgrec.OriginLen]byte) ([]*transaction.Transaction, error) {
	var out []*transaction.Transaction
	seen := map[[32]byte]bool{}
	from := ""
	total := 0
	for page := 0; page < MaxPages; page++ {
		outs, err := c.Ask(ctx, Question{Class: ClassPath, Hall: hall, Origin: hx(origin[:]), Token: from, Limit: MaxPath})
		if err != nil {
			return out, err
		}
		fresh := 0
		for _, o := range outs {
			if seen[o.Txid] {
				continue
			}
			seen[o.Txid] = true
			out = append(out, o.Tx)
			fresh++
		}
		for _, o := range outs {
			total += o.Size
		}
		if total >= MaxChain {
			return out, nil
		}
		// A page is full when the host says there is more, or when it
		// answered the whole page bound: ask again from its last token
		// (the next page starts with it, and it is skipped).
		more := len(outs) > 0 && (len(outs) >= MaxPath || outs[len(outs)-1].Context["more"] == true)
		if !more || fresh == 0 {
			return out, nil
		}
		last := outs[len(outs)-1].Txid
		from = hx(last[:])
	}
	return out, nil
}

// Carrier answers, for reader.Host, from the carrier class. The carrier's
// funding tree is its input's source transaction, as the BEEF hydrates it.
func (c *Client) Carrier(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, commitment [32]byte) (*transaction.Transaction, error) {
	outs, err := c.Ask(ctx, Question{Class: ClassCarrier, Hall: hall, Origin: hx(origin[:]), Commitment: hx(commitment[:])})
	if err != nil {
		return nil, err
	}
	for _, o := range outs {
		if len(o.Tx.Inputs) == 1 && o.Tx.Inputs[0].SourceTransaction != nil {
			return o.Tx, nil
		}
	}
	return nil, nil
}

// Token asks the token class: any token the host holds by txid in hall,
// voided ones included, with the host's context (origin, seq, height,
// kind, status). Nil when the host holds none.
func (c *Client) Token(ctx context.Context, hall string, txid [32]byte) (*Output, error) {
	outs, err := c.Ask(ctx, Question{Class: ClassToken, Hall: hall, Token: hx(txid[:])})
	if err != nil {
		return nil, err
	}
	for i := range outs {
		if outs[i].Txid == txid {
			return &outs[i], nil
		}
	}
	return nil, nil
}

// Org asks the org class: the latest root token and the tip, as the host
// sees them. A hint only: a reader walks for itself.
func (c *Client) Org(ctx context.Context, hall string, origin [borgrec.OriginLen]byte) ([]Output, error) {
	return c.Ask(ctx, Question{Class: ClassOrg, Hall: hall, Origin: hx(origin[:])})
}

// Group asks the group class: a group's current records and the wraps
// they name, as the host sees them.
func (c *Client) Group(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, group [borgrec.GroupIDLen]byte) ([]Output, error) {
	return c.Ask(ctx, Question{Class: ClassGroup, Hall: hall, Origin: hx(origin[:]), Group: hx(group[:])})
}

// Hall is a Client bound to one hall, which is what reader.Host's
// Transactions needs: the token class names the hall.
type Hall struct {
	*Client
	Name string
}

var _ reader.Host = Hall{}

// ForHall binds c to hall.
func (c *Client) ForHall(hall string) Hall { return Hall{Client: c, Name: hall} }

// Transactions implements reader.Host: one token question per txid. A
// txid the host does not hold is left out.
func (h Hall) Transactions(ctx context.Context, txids [][32]byte) ([]*transaction.Transaction, error) {
	var out []*transaction.Transaction
	var errs []error
	for _, id := range txids {
		o, err := h.Token(ctx, h.Name, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if o != nil {
			out = append(out, o.Tx)
		}
	}
	return out, errors.Join(errs...)
}

// Options are how Hosts builds a host list.
type Options struct {
	// HTTP, when set, is the request client every base uses. Its Source
	// must resolve each base on its own (nil, or hostset.DNS): a Static
	// source would send every base to the same list, and the hosts would
	// not be independent.
	HTTP *hostset.Client
	// Min is the fewest bases accepted; zero is MinHosts. One is accepted
	// only when the caller sets Min to 1 itself: a reader with one host
	// believes whatever that host withholds.
	Min int
}

func (o Options) min() int {
	if o.Min <= 0 {
		return MinHosts
	}
	return o.Min
}

// Normalize is a base's one spelling: scheme and host lowercased, the
// host's trailing dot and the scheme's default port dropped, no path
// slash at the end. Only http and https bases with a host are taken.
func Normalize(base string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return "", fmt.Errorf("hostclient: base %q: %w", base, err)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if (scheme != "http" && scheme != "https") || host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("hostclient: base %q: want http(s)://host[:port][/path]", base)
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

// Clients are one Client per independent base. Bases are counted by their
// Normalize spelling, so one host spelled twice counts once; a base that
// does not normalize is an error, and fewer than Options.Min (MinHosts by
// default) is ErrFewHosts. Distinct names can still be one operator, or
// one machine: plurality here is of names, and choosing names run by
// independent operators is the caller's part.
func Clients(bases []string, o Options) ([]*Client, error) {
	seen := map[string]bool{}
	var out []*Client
	for _, b := range bases {
		if strings.TrimSpace(b) == "" {
			continue
		}
		k, err := Normalize(b)
		if err != nil {
			return nil, err
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, &Client{Base: k, HTTP: o.HTTP})
	}
	if len(out) < o.min() {
		return nil, fmt.Errorf("%w: %d of %d", ErrFewHosts, len(out), o.min())
	}
	return out, nil
}

// Hosts builds a reader's host list for hall from several independent
// bases (Clients), each asked on its own.
func Hosts(hall string, bases []string, o Options) ([]reader.Host, error) {
	cs, err := Clients(bases, o)
	if err != nil {
		return nil, err
	}
	out := make([]reader.Host, len(cs))
	for i, c := range cs {
		out[i] = c.ForHall(hall)
	}
	return out, nil
}

// Origins asks one host the origins class: the origins of the
// organizations of hall whose canonical chain has had key as a root key
// (docs/host.md). The answer is freeform, so it is read here, not through
// lookup.Query. A hint only: each origin is the caller's to read.
func (c *Client) Origins(ctx context.Context, hall string, key []byte) ([][borgrec.OriginLen]byte, error) {
	body, err := json.Marshal(map[string]any{"service": borgrec.LookupService,
		"query": Question{Class: ClassOrigins, Hall: hall, Key: hx(key)}})
	if err != nil {
		return nil, err
	}
	res, err := c.hs().Do(ctx, c.Base, func(h hostset.Host) (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, strings.TrimRight(h.Base, "/")+"/lookup", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		return req, nil
	})
	if err != nil {
		return nil, fmt.Errorf("hostclient: %s: %w", c.Base, err)
	}
	for _, r := range res {
		if r.Err != nil {
			continue
		}
		if r.Status != http.StatusOK {
			return nil, fmt.Errorf("%w: %s: status %d: %s", ErrHost, c.Base, r.Status, snippet(r.Body))
		}
		var a struct {
			Type   string `json:"type"`
			Result struct {
				Origins []string `json:"origins"`
			} `json:"result"`
		}
		if err := json.Unmarshal(r.Body, &a); err != nil || a.Type != "freeform" {
			return nil, fmt.Errorf("%w: %s: origins: %v (type %q)", ErrAnswer, c.Base, err, a.Type)
		}
		if len(a.Result.Origins) > MaxOrigins {
			return nil, fmt.Errorf("%w: %s: %d origins, over %d", ErrAnswer, c.Base, len(a.Result.Origins), MaxOrigins)
		}
		out := make([][borgrec.OriginLen]byte, 0, len(a.Result.Origins))
		for _, o := range a.Result.Origins {
			b, err := hex.DecodeString(o)
			if err != nil || len(b) != borgrec.OriginLen {
				return nil, fmt.Errorf("%w: %s: an origin %q", ErrAnswer, c.Base, o)
			}
			out = append(out, [borgrec.OriginLen]byte(b))
		}
		return out, nil
	}
	return nil, fmt.Errorf("hostclient: %s: no host answered", c.Base)
}

// MaxOrigins bounds the origins one host contributes: an answer over it
// is malformed.
const MaxOrigins = 4096

// OriginsOf asks every client the origins class and answers the union,
// sorted: a host that withholds an origin is covered by another that
// answers it, and a host that names a false one costs the caller a read
// that finds no organization under the key. Clients are counted once by
// their Normalize spelling. A host that fails, or answers malformed (over
// MaxOrigins included), is unanswered and its answer is dropped: one bad
// host cannot deny discovery while enough others answer well. At least
// Options.Min hosts (MinHosts by default) must answer; fewer is
// ErrFewHosts, with each failure joined.
func OriginsOf(ctx context.Context, cs []*Client, hall string, key []byte, o Options) ([][borgrec.OriginLen]byte, error) {
	seen := map[[borgrec.OriginLen]byte]bool{}
	asked := map[string]bool{}
	var out [][borgrec.OriginLen]byte
	var errs []error
	answered := 0
	for _, c := range cs {
		k, err := Normalize(c.Base)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if asked[k] {
			continue
		}
		asked[k] = true
		os, err := c.Origins(ctx, hall, key)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		answered++
		for _, x := range os {
			if !seen[x] {
				seen[x] = true
				out = append(out, x)
			}
		}
	}
	if answered < o.min() {
		return nil, fmt.Errorf("%w: %d of %d answered: %w", ErrFewHosts, answered, o.min(), errors.Join(errs...))
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out, nil
}

// Steak is a host's answer to a submission (BRC-22): per topic, the
// outputs it admitted and the inputs it saw spent.
type Steak map[string]struct {
	OutputsToAdmit []uint32 `json:"outputsToAdmit"`
	CoinsToRetain  []uint32 `json:"coinsToRetain"`
	CoinsRemoved   []uint32 `json:"coinsRemoved"`
}

// Submit sends a BEEF to the host's topics (BRC-22, POST /submit). The
// host answers with what each topic admitted; an admission refused is not
// an error here, only a host that does not answer 200.
func (c *Client) Submit(ctx context.Context, topics []string, beef []byte) (Steak, error) {
	tj, err := json.Marshal(topics)
	if err != nil {
		return nil, err
	}
	res, err := c.hs().Do(ctx, c.Base, func(h hostset.Host) (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, strings.TrimRight(h.Base, "/")+"/submit", bytes.NewReader(beef))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("X-Topics", string(tj))
		return req, nil
	})
	if err != nil {
		return nil, fmt.Errorf("hostclient: %s: %w", c.Base, err)
	}
	for _, r := range res {
		if r.Err != nil {
			continue
		}
		if r.Status != http.StatusOK {
			return nil, fmt.Errorf("%w: %s: status %d: %s", ErrHost, c.Base, r.Status, snippet(r.Body))
		}
		var s Steak
		if err := json.Unmarshal(r.Body, &s); err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrAnswer, c.Base, err)
		}
		return s, nil
	}
	return nil, fmt.Errorf("hostclient: %s: no host answered", c.Base)
}

func snippet(b []byte) string {
	if len(b) > 200 {
		b = b[:200]
	}
	return strings.TrimSpace(string(b))
}
