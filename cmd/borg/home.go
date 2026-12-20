package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/headers"
	"github.com/lightwebinc/bcommon/homelock"
	"github.com/lightwebinc/bcommon/jsonwallet"
	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/nodeapi"
	"github.com/lightwebinc/bcommon/publish"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/internal/state2"
	"github.com/lightwebinc/borg/netadapter"
	"github.com/lightwebinc/borg/nodespend"
	"github.com/lightwebinc/borg/reader"
)

// Originator is the name borg's wallet calls are made under.
const Originator = "borg"

// The home's files.
const (
	settingsFile = "borg.json"
	journalFile  = "journal.jsonl"
	coinsFile    = "fee-coins.jsonl"
)

// Defaults.
const (
	defaultWallet    = "http://localhost:3321"
	defaultFeeAmount = 2000
	defaultTimeout   = 30 * time.Second
)

// settings are what a home keeps (borg.json) and what the global flags
// give; a flag given on the command line wins over the home's value.
type settings struct {
	Home      string `json:"-"`
	TakeLease bool   `json:"-"`
	dir       string // the home, resolved
	Hall      string `json:"hall,omitempty"`
	Wallet    string `json:"wallet,omitempty"`
	Hosts     string `json:"hosts,omitempty"`
	Min       int    `json:"min,omitempty"`
	Chain     string `json:"chain,omitempty"`
	HeaderURL string `json:"header_url,omitempty"`
	// Network is the header source's network (main, test or regtest): it
	// sets the proof-of-work floor a header is held to. Empty is what
	// the source's kind implies.
	Network   string `json:"network,omitempty"`
	Settle    string `json:"settle,omitempty"`
	FeeAmount uint64 `json:"fee_amount,omitempty"`
	// Devchain marks a home on a local devchain: its native header source
	// is trusted for block hashes through the devchain's asset API.
	Devchain bool   `json:"devchain,omitempty"`
	Timeout  string `json:"timeout,omitempty"`
	// Orgs are the organizations this home made, by hall: the origin in
	// hex.
	Orgs map[string]string `json:"orgs,omitempty"`
	// NextWallet is the wallet the home takes once a handover or a
	// recovery token mines.
	NextWallet *nextWallet `json:"next_wallet,omitempty"`
}

// nextWallet is a wallet waiting on the token that hands the root to it.
type nextWallet struct {
	Wallet string `json:"wallet"`
	Token  string `json:"token"`
}

func (s *settings) bind(fs *flag.FlagSet) {
	fs.StringVar(&s.Home, "home", "", "the home")
	fs.BoolVar(&s.TakeLease, "take-lease", false, "move the home's lease to this host")
	fs.StringVar(&s.Hall, "hall", "", "the hall")
	fs.StringVar(&s.Wallet, "wallet", "", "the BRC-100 wallet URL")
	fs.StringVar(&s.Hosts, "hosts", "", "overlay hosts, comma separated")
	fs.IntVar(&s.Min, "min", 0, "hosts that must take a submission")
	fs.StringVar(&s.Chain, "chain", "", "the chain view")
	fs.StringVar(&s.HeaderURL, "header-url", "", "the header source")
	fs.StringVar(&s.Network, "network", "", "the header source's network: main, test or regtest")
	fs.StringVar(&s.Settle, "settle", "", "nodes a transaction is broadcast to")
	fs.Uint64Var(&s.FeeAmount, "fee-amount", 0, "satoshis one wallet payment for fees brings in")
	fs.StringVar(&s.Timeout, "timeout", "", "per request")
	fs.BoolVar(&s.Devchain, "devchain", false, "a home on a local devchain")
}

// over is s with every flag given on the command line put over it.
func (s settings) over(f settings, set map[string]bool) settings {
	pick := map[string]func(){
		"hall": func() { s.Hall = f.Hall }, "wallet": func() { s.Wallet = f.Wallet },
		"hosts": func() { s.Hosts = f.Hosts }, "min": func() { s.Min = f.Min },
		"chain": func() { s.Chain = f.Chain }, "header-url": func() { s.HeaderURL = f.HeaderURL },
		"network": func() { s.Network = f.Network },
		"settle":  func() { s.Settle = f.Settle }, "fee-amount": func() { s.FeeAmount = f.FeeAmount },
		"timeout": func() { s.Timeout = f.Timeout }, "devchain": func() { s.Devchain = f.Devchain },
	}
	for k, fn := range pick {
		if set[k] {
			fn()
		}
	}
	s.Home, s.TakeLease = f.Home, f.TakeLease
	return s
}

func (s settings) timeout() (time.Duration, error) {
	if s.Timeout == "" {
		return defaultTimeout, nil
	}
	d, err := time.ParseDuration(s.Timeout)
	if err != nil || d <= 0 {
		return 0, usage("timeout %q: want a positive duration", s.Timeout)
	}
	return d, nil
}

func (s settings) hosts() []string {
	var out []string
	for _, h := range strings.Split(s.Hosts, ",") {
		if h = strings.TrimSpace(h); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// homeDir is the home: -home, else $BORG_HOME, else ~/.borg.
func (g *global) homeDir() (string, error) {
	if g.flags.Home != "" {
		return filepath.Abs(g.flags.Home)
	}
	if h := g.getenv("BORG_HOME"); h != "" {
		return filepath.Abs(h)
	}
	u, err := os.UserHomeDir()
	if err != nil {
		return "", usage("no home: give -home or BORG_HOME")
	}
	return filepath.Join(u, ".borg"), nil
}

func readSettings(dir string) (settings, error) {
	var s settings
	b, err := os.ReadFile(filepath.Join(dir, settingsFile)) //nolint:gosec // the operator's own home
	if errors.Is(err, os.ErrNotExist) {
		return s, usage("no home at %s: run borg init", dir)
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("%s: %w", settingsFile, err)
	}
	return s, nil
}

func writeSettings(dir string, s settings) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, settingsFile+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, settingsFile))
}

// env is what a command works with: the home's settings, the wallet, the
// engine and the reader's sources.
type env struct {
	dir     string
	s       settings
	w       wallet.Interface
	root    *engine2.Keys
	j       *state2.Journal
	e       *engine2.Engine
	net     engine2.Net
	hosts   []*hostclient.Client
	headers reader.Headers
	spends  reader.Spends
	// nodes are the spend sources, each with the transaction source of
	// the same node: discovery's proof that an origin is pruned
	nodes  []spendNode
	funder engine2.Funder
	rd     map[string]*reader.Reader
	now    func() time.Time
	unlock func()
	stdout io.Writer
	stderr io.Writer
	// find narrows discovery to an organization of this name
	find string
}

func (e *env) close() {
	if e.j != nil {
		_ = e.j.Close()
	}
	if e.unlock != nil {
		e.unlock()
	}
}

// backends are the outside pieces of an env: what the tests replace.
type backends struct {
	w       wallet.Interface
	net     engine2.Net
	hosts   []*hostclient.Client
	headers reader.Headers
	spends  reader.Spends
	nodes   []spendNode
	funder  engine2.Funder
	now     func() time.Time
}

// spendNode is one configured spend source and the transaction source of
// the same node.
type spendNode struct {
	spends reader.Spends
	tx     nodeapi.TxSource
}

// openWallet opens a BRC-100 wallet by URL. Tests replace it.
var openWallet = func(url string, timeout time.Duration) (wallet.Interface, error) {
	w, err := jsonwallet.Open(Originator, url, timeout)
	if err != nil {
		return nil, usage("wallet %s: %v", url, err)
	}
	return w, nil
}

// openKeys is the keys of the wallet at url, for a second wallet a
// command names (a device, the next root, the recovery key).
func (e *env) openKeys(ctx context.Context, url string) (*engine2.Keys, wallet.Interface, error) {
	to, err := e.s.timeout()
	if err != nil {
		return nil, nil, err
	}
	w, err := openWallet(url, to)
	if err != nil {
		return nil, nil, err
	}
	k, err := engine2.NewKeys(ctx, w, Originator)
	if err != nil {
		return nil, nil, fmt.Errorf("wallet %s: %w", url, err)
	}
	return k, w, nil
}

// setWallet makes url the home's wallet: after a handover or a recovery
// to a new root.
func (e *env) setWallet(url string) error {
	s, err := readSettings(e.dir)
	if err != nil {
		return err
	}
	s.Wallet = url
	return writeSettings(e.dir, s)
}

// pendWallet records url as the home's wallet once the token txid mines.
func (e *env) pendWallet(url, txid string) error {
	s, err := readSettings(e.dir)
	if err != nil {
		return err
	}
	s.NextWallet = &nextWallet{Wallet: url, Token: txid}
	return writeSettings(e.dir, s)
}

// takeWallet settles a wallet waiting on its token: taken once the token
// is mined (or sent to the hosts, which takes it mined), dropped once the
// token is dead; otherwise it waits on.
func (e *env) takeWallet(g *global) error {
	s, err := readSettings(e.dir)
	if err != nil || s.NextWallet == nil {
		return err
	}
	nw := *s.NextWallet
	ent, _, ok := e.j.Get(nw.Token)
	switch {
	case ok && (ent.Status == state2.Mined || ent.Status == state2.Sent):
		s.Wallet = nw.Wallet
		g.out("wallet   %s (token %s mined)", nw.Wallet, nw.Token)
	case !ok || e.e.Dead(nw.Token):
		g.say("borg: notice: token %s is void: the home keeps its wallet, not %s", nw.Token, nw.Wallet)
	default:
		return nil
	}
	s.NextWallet = nil
	return writeSettings(e.dir, s)
}

// openBackends makes the backends from the settings. Tests replace it.
var openBackends = func(_ context.Context, s settings, j *state2.Journal) (*backends, error) {
	to, err := s.timeout()
	if err != nil {
		return nil, err
	}
	wu := s.Wallet
	if wu == "" {
		wu = defaultWallet
	}
	w, err := openWallet(wu, to)
	if err != nil {
		return nil, err
	}
	if s.HeaderURL == "" || s.Chain == "" || s.Settle == "" {
		return nil, usage("the home needs a header source, a chain view and a node to broadcast to (-header-url, -chain, -settle)")
	}
	hc, err := headers.NewSource(s.HeaderURL)
	if err != nil {
		return nil, usage("header-url: %v", err)
	}
	switch s.Network {
	case "":
	case headers.Mainnet, headers.Testnet, headers.Regtest:
		hc.Network = s.Network
	default:
		return nil, usage("network %q: want main, test or regtest", s.Network)
	}
	chain, err := nodeapi.ParseChain(s.Chain, nodeapi.ChainOptions{Headers: hc})
	if err != nil {
		return nil, usage("chain: %v", err)
	}
	hdr, err := newHeaderChain(s, hc, chain)
	if err != nil {
		return nil, err
	}
	hosts, err := hostclient.Clients(s.hosts(), hostclient.Options{Min: s.Min})
	if err != nil {
		return nil, usage("hosts: %v", err)
	}
	// "Unspent" names the chain view's own best block, as of which it
	// answered; a devchain's asset API carries no header fields, so there
	// the tip is the devchain's header source, the same process.
	var tip nodespend.Tip = hdr
	if a, ok := chain.Spends.(*nodeapi.Asset); ok && !s.Devchain {
		tip = nodespend.AssetTip(a)
	}
	src := &nodespend.Source{Spends: chain, Tip: tip, Proofs: chain}
	if len(chain.Tx) > 0 {
		src.Tx = chain
	}
	n := &netadapter.Net{Hosts: hosts, Min: s.Min, Headers: hc, Proofs: []nodeapi.ProofSource{chain},
		Known: []nodeapi.KnownSource{chain}, Tx: []nodeapi.TxSource{chain}, Spends: nodespend.Spenders{src}}
	for _, u := range strings.Split(s.Settle, ",") {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		rpc, ok := strings.CutPrefix(u, "rpc:")
		if !ok {
			return nil, usage("settle %q: want rpc:URL", u)
		}
		r, err := rpcClient(rpc, os.Getenv)
		if err != nil {
			return nil, err
		}
		n.Broadcasters = append(n.Broadcasters, &publish.RPCSettler{RPC: r})
	}
	amount := s.FeeAmount
	if amount == 0 {
		amount = defaultFeeAmount
	}
	// every configured spend source, each with its own node's transactions
	// (one -chain today: its spend view, which serves transactions too)
	var nodes []spendNode
	if tx, ok := chain.Spends.(nodeapi.TxSource); ok {
		nodes = append(nodes, spendNode{spends: src, tx: tx})
	}
	views := make([]reader.Spends, 0, len(nodes))
	for _, nd := range nodes {
		views = append(views, nd.spends)
	}
	if len(views) == 0 {
		views = []reader.Spends{src}
	}
	f := &WalletFunder{W: w, Originator: Originator, Amount: amount, Journal: j, Coins: filepath.Join(s.dir, coinsFile),
		Spends: views, Tip: hdr.CurrentHeight}
	return &backends{w: w, net: n, hosts: hosts, headers: hdr, spends: src, nodes: nodes, funder: f}, nil
}

// headerChain is the reader's header chain over a header source. The hash
// of a block by height is the source's checked header, and nothing else:
// a check failure, a transport error or an unknown height is an error. Only
// a home marked -devchain, whose header source is the native devchain one
// (no header fields to check), takes the hash from the devchain's asset
// API, which is the same process as its header source.
type headerChain struct {
	c     *headers.Client
	asset *nodeapi.Asset // set only on a devchain home
}

// newHeaderChain refuses a native header source outside a devchain home,
// and a devchain home without a native source and an asset chain view.
func newHeaderChain(s settings, hc *headers.Client, chain *nodeapi.Sources) (headerChain, error) {
	kind, _, _, err := headers.Parse(s.HeaderURL)
	if err != nil {
		return headerChain{}, usage("header-url: %v", err)
	}
	h := headerChain{c: hc}
	switch {
	case s.Devchain && kind != headers.Native:
		return h, usage("-devchain takes the devchain's own header source (a native URL)")
	case s.Devchain:
		a, ok := chain.Spends.(*nodeapi.Asset)
		if !ok {
			return h, usage("-devchain takes the devchain's asset API as the chain view (asset:URL)")
		}
		h.asset = a
	case kind == headers.Native:
		return h, usage("header-url %q carries no header fields to check: give a header service, or -devchain for a local devchain", s.HeaderURL)
	}
	return h, nil
}

func (h headerChain) IsValidRootForHeight(ctx context.Context, root *chainhash.Hash, height uint32) (bool, error) {
	return h.c.IsValidRootForHeight(ctx, root, height)
}

func (h headerChain) CurrentHeight(ctx context.Context) (uint32, error) {
	return h.c.CurrentHeight(ctx)
}

func (h headerChain) HashAt(ctx context.Context, height uint32) (chainhash.Hash, error) {
	if h.asset == nil {
		hd, err := h.c.HeaderAt(ctx, height)
		if err != nil {
			return chainhash.Hash{}, err
		}
		return hd.Hash, nil
	}
	s, err := h.asset.HashAtHeight(ctx, height)
	if err != nil {
		return chainhash.Hash{}, err
	}
	hh, err := chainhash.NewHashFromHex(s)
	if err != nil {
		return chainhash.Hash{}, err
	}
	return *hh, nil
}

// Tip is the best block, for nodespend.
func (h headerChain) Tip(ctx context.Context) (chainhash.Hash, uint32, error) {
	n, err := h.CurrentHeight(ctx)
	if err != nil {
		return chainhash.Hash{}, 0, err
	}
	hash, err := h.HashAt(ctx, n)
	return hash, n, err
}

// open locks the home and makes the env.
func (g *global) open(ctx context.Context) (*env, error) {
	dir, err := g.homeDir()
	if err != nil {
		return nil, err
	}
	s, err := readSettings(dir)
	if err != nil {
		return nil, err
	}
	s = s.over(g.flags, g.set)
	s.dir = dir
	unlock, err := homelock.Lock(ctx, dir, homelock.Options{TakeLease: s.TakeLease, Override: "-take-lease"})
	if err != nil {
		return nil, fmt.Errorf("home %s: %w", dir, err)
	}
	e := &env{dir: dir, s: s, unlock: unlock, rd: map[string]*reader.Reader{}, stdout: g.stdout, stderr: g.stderr}
	if s.Network != "" && s.Network != headers.Mainnet {
		g.say("borg: network %s: headers are held to its proof-of-work floor, not main's", s.Network)
	}
	if e.j, err = state2.Open(filepath.Join(dir, journalFile)); err != nil {
		e.close()
		return nil, err
	}
	b, err := openBackends(ctx, s, e.j)
	if err != nil {
		e.close()
		return nil, err
	}
	e.w, e.net, e.hosts, e.headers, e.spends, e.nodes, e.funder, e.now = b.w, b.net, b.hosts, b.headers, b.spends, b.nodes, b.funder, b.now
	if e.now == nil {
		e.now = time.Now
	}
	if e.root, err = engine2.NewKeys(ctx, e.w, Originator); err != nil {
		e.close()
		return nil, fmt.Errorf("wallet: %w", err)
	}
	e.e = &engine2.Engine{Builder: engine2.Builder{Fees: mint.DefaultFees, Funder: b.funder}, J: e.j, Net: e.net,
		Tip: e.headers.CurrentHeight, Carrier: e.carrier,
		Notify: func(n engine2.Notice) {
			if n.Err != nil {
				g.say("borg: %s %s: %v", n.What, n.Txid, n.Err)
			} else if g.verbose {
				g.say("borg: %s %s", n.What, n.Txid)
			}
		}}
	return e, nil
}

// hall is the hall a command works in: -hall, else the home's.
func (e *env) hall() (string, error) {
	if e.s.Hall == "" {
		return "", usage("no hall: give -hall or run borg hall new")
	}
	if err := borgrec.CheckHall(e.s.Hall); err != nil {
		return "", usage("hall %q: %v", e.s.Hall, err)
	}
	return e.s.Hall, nil
}

// origin is the organization this home made in the hall.
func (e *env) origin(ctx context.Context, hall string) ([borgrec.OriginLen]byte, error) {
	var o [borgrec.OriginLen]byte
	h, ok := e.s.Orgs[hall]
	if !ok {
		return e.discover(ctx, hall)
	}
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != len(o) {
		return o, fmt.Errorf("%s: origin %q is not 36 bytes of hex", settingsFile, h)
	}
	copy(o[:], b)
	return o, nil
}

// discover finds the organization of a home that holds none in hall (a
// wallet restored into an empty home): the hosts' origins class for the
// wallet's identity key, at least Min of them answering, each origin then
// read and verified through the hosts (the reader's rule: two or more
// agreeing) and kept only when this wallet made it: its root is this
// wallet's key and so is the root of its seq 0 token (reader Creator). The
// origins class lists every organization whose spine has had the key as a
// root, and a recovery token names any root it likes without that key's
// signature (spec 8), so anyone holding a recovery key can put an
// organization under this wallet's key; one this wallet did not make is
// listed, never recorded on its own (borg org use -yes ORIGIN follows it),
// and so is one whose read does not show its maker.
// Exactly one is recorded in the home; none, or more than one (narrow with
// org show -name), is refused. An origin that cannot be read may be this
// wallet's own, so it stops discovery (exit 3, nothing recorded). With
// -name and exactly one readable origin of that name, an origin whose spend
// source did not answer and that is proven past the node's retention
// (pruned) is not a read that may pass, but it may still be this wallet's
// live organization (a node keeps a transaction only until all its outputs
// are spent, so a live organization's origin is pruned too): discovery then
// records nothing either, and names the readable origin and the skipped
// ones for the operator to choose with borg org use ORIGIN (exit 1).
func (e *env) discover(ctx context.Context, hall string) ([borgrec.OriginLen]byte, error) {
	var none [borgrec.OriginLen]byte
	if len(e.hosts) == 0 {
		return none, usage("this home has no organization in %s: run borg org create", hall)
	}
	os, err := hostclient.OriginsOf(ctx, e.hosts, hall, e.root.Pub(), hostclient.Options{Min: e.s.Min})
	if err != nil {
		return none, incomplete("this home has no organization in %s, and the hosts could not be asked for one: %v", hall, err)
	}
	var found [][borgrec.OriginLen]byte
	var names []string
	var notMade []string // rooted at this wallet's key, made by another
	var makers []string  // each of notMade's origin, name and maker, for the pruned list
	var unread []error
	type maybe struct {
		o   [borgrec.OriginLen]byte
		err error
	}
	var maybePruned []maybe
	var tips [][32]byte
	for _, o := range os {
		org, err := e.reader(hall).Read(ctx, hall, o)
		switch {
		case errors.Is(err, reader.ErrNoOrg):
			continue // a host named an origin no chain stands behind
		case err != nil && e.find != "" && errors.Is(err, reader.ErrNoAnswer):
			// the spend source did not answer: perhaps pruned, proven
			// below once the readable match is known
			maybePruned = append(maybePruned, maybe{o, err})
			continue
		case err != nil:
			// a read that fails for now may be this wallet's own: record
			// nothing rather than another organization
			unread = append(unread, fmt.Errorf("the origin %x could not be read now: %w", o, err))
			continue
		case org.Walk == nil || org.Walk.TipOrg == nil:
			unread = append(unread, fmt.Errorf("the origin %x has no verified state yet", o))
			continue
		case !bytes.Equal(org.Walk.TipOrg.Org, e.root.Pub()):
			continue
		}
		if e.find != "" && org.Walk.TipOrg.Name != e.find {
			continue
		}
		if c, ok := creatorOf(org); !ok || !bytes.Equal(c, e.root.Pub()) {
			maker := "maker not shown"
			if ok {
				maker = fmt.Sprintf("made by key %x", c)
			}
			notMade = append(notMade, fmt.Sprintf("%x %s (%s)", o, org.Walk.TipOrg.Name, maker))
			makers = append(makers, fmt.Sprintf("%x %s (readable, %s)", o, org.Walk.TipOrg.Name, maker))
			continue
		}
		found = append(found, o)
		tips = append(tips, org.Walk.Tip)
		names = append(names, fmt.Sprintf("%x %s", o, org.Walk.TipOrg.Name))
	}
	if len(unread) > 0 {
		return none, incomplete("this home has no organization in %s, and %v", hall, unread[0])
	}
	if len(maybePruned) > 0 && len(found) == 1 {
		// one readable match: an unread origin is skipped only when
		// proven past the node's retention, the match's tip (a token
		// whose output is unspent, so every node serves it) the proof
		// the node answers at all
		for _, m := range maybePruned {
			if !e.pruned(ctx, hall, m.o, found[0], tips[0]) {
				return none, incomplete("this home has no organization in %s, and the origin %x could not be read now: %v", hall, m.o, m.err)
			}
		}
		// a skipped origin may be this wallet's live organization (its
		// origin pruned like any other spent output): record nothing,
		// the operator chooses, from each readable origin with its maker
		// (this wallet's own told from one planted under its key)
		list := []string{fmt.Sprintf("%x %s (readable, made by this wallet)", found[0], e.find)}
		list = append(list, makers...)
		for _, m := range maybePruned {
			list = append(list, fmt.Sprintf("%x (pruned)", m.o))
		}
		return none, refused("this home has no organization in %s, and records none on its own: the one readable organization named %s is %x, made by this wallet, and %d origin(s) of this wallet past the node's retention (pruned) could not be read, any of which may be a live organization of that name. Check, then follow one with borg org use ORIGIN:\n  %s",
			hall, e.find, found[0], len(maybePruned), strings.Join(list, "\n  "))
	} else if len(maybePruned) > 0 && len(found) == 0 {
		// with no readable organization of this wallet's own (one planted
		// under its key is no proof the node answers for this wallet),
		// an unread origin may be its own: a retry, never the not-made
		// refusal
		return none, incomplete("this home has no organization in %s, and the origin %x could not be read now: %v", hall, maybePruned[0].o, maybePruned[0].err)
	}
	switch len(found) {
	case 0:
		if len(notMade) > 0 {
			return none, refused("this home has no organization in %s that this wallet made; the hosts verify %d rooted at its key that another key made (a handover or a recovery to this key), never recorded on their own: whoever holds one's recovery key can recover it away from this home. Check, then follow one with borg org use -yes ORIGIN:\n  %s", hall, len(notMade), strings.Join(notMade, "\n  "))
		}
		return none, usage("this home has no organization in %s, and the hosts verify none under this wallet: run borg org create", hall)
	case 1:
		if err := e.keep(hall, found[0]); err != nil {
			return none, err
		}
		_, _ = fmt.Fprintf(e.stderr, "borg: found the organization %x in %s through the hosts; recorded in this home\n", found[0], hall)
		if len(notMade) > 0 {
			_, _ = fmt.Fprintf(e.stderr, "borg: warning: %d more rooted at this wallet's key that another key made, not followed:\n  %s\n", len(notMade), strings.Join(notMade, "\n  "))
		}
		return found[0], nil
	}
	return none, refused("this wallet roots %d organizations in %s; name one with org show -name:\n  %s", len(found), hall, strings.Join(names, "\n  "))
}

// retentionDepth is the depth, in blocks, past which a node may have
// pruned an organization's origin: the retention the documentation asks
// of a spend source (docs/host.md), 2016 blocks.
const retentionDepth = 2016

// pruned says the origin o is past the node's retention, positively, on
// every configured node: a host gives a token spending o, its proof
// checked against this home's headers at least retentionDepth blocks below
// their tip; the node's spend source answers o with a 404; the node does
// not serve the origin's transaction (404 from the transaction fetch, which
// needs no spend index); and the same node serves known, a transaction it
// must hold (the tip token known of the live organization live, whose
// output is unspent), a host proving known mined, against this home's
// headers, no lower than the spender of o (so no lower than o itself).
// Serving a tip mined past o but not o rules out a route miss, a node down
// or lagging behind o, or one without the index. The node may serve the
// rest of the chain or none of it: it prunes a transaction once all its
// outputs are spent, and the lab shows both. Anything else is not proof.
func (e *env) pruned(ctx context.Context, hall string, o, live [borgrec.OriginLen]byte, known [32]byte) bool {
	if len(e.nodes) == 0 || e.headers == nil {
		return false
	}
	tip, err := e.headers.CurrentHeight(ctx)
	if err != nil || tip < retentionDepth {
		return false
	}
	spender, ok := e.proven(ctx, hall, o, func(tx *transaction.Transaction) bool { return spendsOutpoint(tx, o) })
	if !ok || spender+retentionDepth > tip {
		return false
	}
	mined, ok := e.proven(ctx, hall, live, func(tx *transaction.Transaction) bool { return [32]byte(*tx.TxID()) == known })
	if !ok || mined < spender {
		return false
	}
	origin := chainhash.Hash([32]byte(o[:32])).String()
	for _, nd := range e.nodes {
		if nd.spends == nil || nd.tx == nil {
			return false
		}
		if _, err := nd.spends.Spend(ctx, o); err == nil || !nodeapi.IsHTTP(err, http.StatusNotFound) {
			return false
		}
		if _, err := nd.tx.TxRaw(ctx, origin); err == nil || !nodeapi.IsNotFound(err) {
			return false
		}
		if _, err := nd.tx.TxRaw(ctx, chainhash.Hash(known).String()); err != nil {
			return false
		}
	}
	return true
}

// proven is the lowest height at which a host gives a transaction of the
// chain on o that match picks, its proof checked against this home's
// headers; ok when there is one.
func (e *env) proven(ctx context.Context, hall string, o [borgrec.OriginLen]byte, match func(*transaction.Transaction) bool) (uint32, bool) {
	var height uint32
	ok := false
	for _, h := range e.hosts {
		txs, err := h.ForHall(hall).Chain(ctx, hall, o)
		if err != nil {
			continue
		}
		for _, tx := range txs {
			mp := tx.MerklePath
			if mp == nil || !match(tx) || (ok && mp.BlockHeight >= height) {
				continue
			}
			root, err := mp.ComputeRoot(tx.TxID())
			if err != nil {
				continue
			}
			if valid, err := e.headers.IsValidRootForHeight(ctx, root, mp.BlockHeight); err == nil && valid {
				height, ok = mp.BlockHeight, true
			}
		}
	}
	return height, ok
}

// spendsOutpoint says tx spends o.
func spendsOutpoint(tx *transaction.Transaction, o [borgrec.OriginLen]byte) bool {
	for _, in := range tx.Inputs {
		if in.SourceTXID != nil && borgrec.Outpoint([32]byte(*in.SourceTXID), in.SourceTxOutIndex) == o {
			return true
		}
	}
	return false
}

// keep records the organization's origin in the home.
func (e *env) keep(hall string, o [borgrec.OriginLen]byte) error {
	s, err := readSettings(e.dir)
	if err != nil {
		return err
	}
	if s.Orgs == nil {
		s.Orgs = map[string]string{}
	}
	s.Orgs[hall] = hex.EncodeToString(o[:])
	e.s.Orgs = s.Orgs
	return writeSettings(e.dir, s)
}

// dropVoided forgets an organization whose chain tree the network proved
// dead (its fee coin spent elsewhere): its origin can never exist, and
// org create may run again.
func (e *env) dropVoided(g *global) error {
	if len(e.s.Orgs) == 0 {
		return nil
	}
	dead := map[string]bool{}
	for _, t := range e.j.List(func(x state2.Entry) bool { return x.Kind == state2.KindTree && x.Status == state2.Void }) {
		if !e.e.Dead(t.Txid) {
			continue // a twin adopted in its place is live
		}
		if _, tx, ok := e.j.Get(t.Txid); ok && tx != nil {
			o := borgrec.Outpoint(borgrec.Txid(tx), 0)
			dead[hex.EncodeToString(o[:])] = true
		}
	}
	s, err := readSettings(e.dir)
	if err != nil {
		return err
	}
	changed := false
	for hall, o := range s.Orgs {
		if dead[o] {
			delete(s.Orgs, hall)
			changed = true
			g.say("borg: the organization in %s was never created: its chain tree is void; run borg org create again", hall)
		}
	}
	if !changed {
		return nil
	}
	e.s.Orgs = s.Orgs
	return writeSettings(e.dir, s)
}

func (e *env) reader(hall string) *reader.Reader {
	if r, ok := e.rd[hall]; ok {
		return r
	}
	hs := make([]reader.Host, len(e.hosts))
	for i, h := range e.hosts {
		hs[i] = h.ForHall(hall)
	}
	r := &reader.Reader{Hosts: hs, Spends: e.spends, Headers: e.headers, Now: e.now}
	e.rd[hall] = r
	return r
}

// cmdInit creates the home with the global flags given.
func cmdInit(ctx context.Context, g *global, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(g.stderr)
	if err := fs.Parse(args); err != nil {
		return helpOrUsage(err)
	}
	dir, err := g.homeDir()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, settingsFile)); err == nil {
		return refused("a home is at %s already", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	s := settings{}.over(g.flags, g.set)
	if s.Hall != "" {
		if err := borgrec.CheckHall(s.Hall); err != nil {
			return usage("hall %q: %v", s.Hall, err)
		}
	}
	if _, err := s.timeout(); err != nil {
		return err
	}
	if err := writeSettings(dir, s); err != nil {
		return err
	}
	g.out("home     %s", dir)
	e, err := g.open(ctx)
	if err != nil {
		return fmt.Errorf("the home is made, but does not open: %w", err)
	}
	defer e.close()
	g.out("root     %x (the wallet's identity key)", e.root.Pub())
	return nil
}

// cmdConfirm resends what is unsent and confirms what was sent.
func cmdConfirm(ctx context.Context, g *global, args []string) error {
	fs := flag.NewFlagSet("confirm", flag.ContinueOnError)
	fs.SetOutput(g.stderr)
	if err := fs.Parse(args); err != nil {
		return helpOrUsage(err)
	}
	e, err := g.open(ctx)
	if err != nil {
		return err
	}
	defer e.close()
	rerr := e.e.Resend(ctx)
	n, cerr := e.e.Confirm(ctx)
	g.out("confirmed %d", n)
	if err := e.dropVoided(g); err != nil {
		return err
	}
	if err := e.takeWallet(g); err != nil {
		return err
	}
	left := e.e.Outstanding(ctx)
	if err := errors.Join(rerr, cerr); err != nil {
		return incomplete("%d still unconfirmed: %v", left, err)
	}
	if left > 0 && left == e.e.Shallow() {
		return incomplete("%d still unconfirmed: waiting for the winning transaction to be %d blocks deep", left, engine2.FinalDepth)
	}
	if left > 0 {
		return incomplete("%d still unconfirmed", left)
	}
	return nil
}

// cmdHallNew makes a hall name and keeps it as the home's.
func cmdHallNew(g *global, args []string) error {
	fs := flag.NewFlagSet("hall new", flag.ContinueOnError)
	fs.SetOutput(g.stderr)
	if err := fs.Parse(args); err != nil {
		return helpOrUsage(err)
	}
	if fs.NArg() != 1 {
		return usage("hall new <name>")
	}
	h, err := borgrec.NewHall(fs.Arg(0), nil)
	if err != nil {
		return usage("%v", err)
	}
	dir, err := g.homeDir()
	if err != nil {
		return err
	}
	s, err := readSettings(dir)
	if err != nil {
		return err
	}
	if s.Hall == "" {
		s.Hall = h
		if err := writeSettings(dir, s); err != nil {
			return err
		}
	}
	g.out("hall     %s", h)
	g.out("topic    %s", borgrec.Topic(h))
	g.out("BORG_HALLS=%s", h)
	return nil
}

// rpcClient is a node RPC client for a -settle URL. Credentials come from
// the URL's userinfo, else BORG_RPC_USER and BORG_RPC_PASS. The userinfo is
// taken off the URL, so no log line or error carries it.
func rpcClient(raw string, getenv func(string) string) (*nodeapi.RPC, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, usage("settle: want rpc:http[s]://host:port/")
	}
	r := &nodeapi.RPC{ID: Originator, User: getenv("BORG_RPC_USER"), Pass: getenv("BORG_RPC_PASS")}
	if u.User != nil {
		r.User = u.User.Username()
		r.Pass, _ = u.User.Password()
		u.User = nil
	}
	r.URL = u.String()
	return r, nil
}

// carrier is a carrier the hosts hold, for a predecessor this home's
// journal did not build.
func (e *env) carrier(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, txid [32]byte) (*transaction.Transaction, error) {
	var errs []error
	for _, h := range e.hosts {
		tx, err := h.ForHall(hall).Carrier(ctx, hall, origin, txid)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if tx != nil && borgrec.Txid(tx) == txid {
			return tx, nil
		}
	}
	return nil, errors.Join(errs...)
}
