package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/template/p2pkh"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/nodeapi"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/borgtest"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/internal/readertest"
	"github.com/lightwebinc/borg/internal/state2"
	"github.com/lightwebinc/borg/principalchain"
	"github.com/lightwebinc/borg/reader"
)

// world is a local chain and its hosts: every broadcast mined in a block
// of its own, every carrier published, the HTTP hosts synced after each.
type world struct {
	mu    sync.Mutex
	w     *readertest.World
	hosts []*borgtest.HTTPHost
	txs   map[[32]byte]*transaction.Transaction
	// hide, when set, keeps the hosts' index as it is (they lag).
	hide bool
	// unsent, while above zero, answers that many broadcasts as a node
	// that has not seen the parent yet.
	unsent int
	// refused are the transactions answered so; elsewhere marks an
	// outpoint spent by another transaction
	refused   []*transaction.Transaction
	elsewhere map[string]bool
	// spender, when set for an outpoint, is the transaction named as its spender
	spender map[string][32]byte
	// hold, when set, keeps what is broadcast in the mempool until mine,
	// and the hosts take a token only as a node-backed host does: once it
	// is submitted, mined (index.TokenNeeds' shape).
	hold bool
	pool []*transaction.Transaction
	// late, while set, keeps every new fee coin from the node until see:
	// a wallet's payment not yet there. A transaction spending one, or one
	// the node answered so, is "missing inputs".
	late   bool
	unseen map[chainhash.Hash]bool
	// fees counts the fee coins paid
	fees int
	// spendFault, when set for an outpoint, is the spend source's answer
	// to it in the homes' backends (the reader's and discovery's)
	spendFault map[[borgrec.OriginLen]byte]error
	// txGone are mined transactions the node no longer serves (pruned);
	// txDown, the node serves none (a route miss, a node down)
	txGone map[[32]byte]bool
	txDown bool
	// txErr, when set for a transaction, is the node's answer to its fetch
	// (a 500, a timeout)
	txErr map[[32]byte]error
}

// worldTx is the node's transaction source: what the world mined, but
// world.txGone and everything while world.txDown, a 404.
type worldTx struct{ x *world }

func (w worldTx) TxRaw(_ context.Context, txid string) ([]byte, error) {
	w.x.mu.Lock()
	defer w.x.mu.Unlock()
	h, err := chainhash.NewHashFromHex(txid)
	if err != nil {
		return nil, err
	}
	if err := w.x.txErr[[32]byte(*h)]; err != nil {
		return nil, err
	}
	tx, ok := w.x.txs[[32]byte(*h)]
	if !ok || w.x.txDown || w.x.txGone[[32]byte(*h)] {
		return nil, &nodeapi.HTTPError{Method: "GET", Path: "/api/v1/tx/" + txid, Status: 404, Body: "NOT_FOUND"}
	}
	return tx.Bytes(), nil
}

// faultSpends is the world's spend source with world.spendFault on top.
type faultSpends struct {
	x     *world
	inner reader.Spends
}

func (f faultSpends) Spend(ctx context.Context, o [borgrec.OriginLen]byte) (reader.Spend, error) {
	if err := f.x.spendFault[o]; err != nil {
		return reader.Spend{}, err
	}
	return f.inner.Spend(ctx, o)
}

func (x *world) pooled(id [32]byte) *transaction.Transaction {
	for _, tx := range x.pool {
		if borgrec.Txid(tx) == id {
			return tx
		}
	}
	return nil
}

// mine is one block of the mempool, in the order it was sent.
func (x *world) mine() {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, tx := range x.pool {
		id := borgrec.Txid(tx)
		x.txs[id] = tx
		x.w.Mine(tx, x.w.Tip+1)
		if _, err := borgrec.ReadToken(tx); err == nil {
			x.w.Withhold(id)
		}
	}
	x.pool = nil
	x.w.Tip++
	x.sync()
}

// see brings every fee coin to the node.
func (x *world) see() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.late, x.unseen = false, map[chainhash.Hash]bool{}
}

// missing says an input of tx is not at the node.
func (x *world) missing(tx *transaction.Transaction) bool {
	for _, in := range tx.Inputs {
		if in.SourceTXID != nil && x.unseen[*in.SourceTXID] {
			return true
		}
	}
	return false
}

func newWorld(t *testing.T, n int) *world {
	w := readertest.New()
	w.Tip = 100
	w.SendTx = true
	x := &world{w: w, txs: map[[32]byte]*transaction.Transaction{}, unseen: map[chainhash.Hash]bool{}}
	for i := 0; i < n; i++ {
		h := borgtest.NewHTTPHost(w)
		t.Cleanup(h.Close)
		x.hosts = append(x.hosts, h)
	}
	return x
}

func (x *world) sync() {
	if x.hide {
		return
	}
	for _, h := range x.hosts {
		h.Sync()
	}
}

func (x *world) clients() []*hostclient.Client {
	var out []*hostclient.Client
	for _, h := range x.hosts {
		out = append(out, &hostclient.Client{Base: h.URL})
	}
	return out
}

func (x *world) tip() uint32 {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.w.Tip
}

// blocks moves the tip on n empty blocks.
func (x *world) blocks(n uint32) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.w.Tip += n
	x.sync()
}

func (x *world) Broadcast(_ context.Context, tx *transaction.Transaction) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	id := borgrec.Txid(tx)
	if _, ok := x.txs[id]; ok || x.pooled(id) != nil {
		return nil
	}
	if x.missing(tx) {
		// it is not at the node; what spends it is not either
		x.unseen[chainhash.Hash(id)] = true
		return errors.New("sendrawtransaction: rpc error -25: TX rejected: Missing inputs")
	}
	delete(x.unseen, chainhash.Hash(id))
	if x.unsent > 0 {
		x.unsent--
		x.refused = append(x.refused, tx)
		return errors.New("sendrawtransaction: rpc error -25: TX rejected: Missing inputs")
	}
	// first spender wins, as a node's mempool
	all := append([]*transaction.Transaction(nil), x.pool...)
	for _, o := range x.txs {
		all = append(all, o)
	}
	for _, o := range all {
		for _, a := range o.Inputs {
			for _, b := range tx.Inputs {
				if a.SourceTXID != nil && b.SourceTXID != nil && *a.SourceTXID == *b.SourceTXID && a.SourceTxOutIndex == b.SourceTxOutIndex {
					other := borgrec.Txid(o)
					return fmt.Errorf("txn-mempool-conflict with %x", other[:4])
				}
			}
		}
	}
	if x.hold {
		x.pool = append(x.pool, tx)
		return nil
	}
	x.txs[id] = tx
	x.w.Mine(tx, x.w.Tip+1)
	x.sync()
	return nil
}

func (x *world) Submit(_ context.Context, _ string, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if tx.LockTime == borgrec.CarrierLockTime || x.hold {
		if err := x.w.Submit(tx, sources...); err != nil {
			return fmt.Errorf("%w: %w", engine2.ErrRefused, err)
		}
	}
	if x.hold {
		x.w.Release(borgrec.Txid(tx))
	}
	x.sync()
	return nil
}

func (x *world) Status(_ context.Context, id chainhash.Hash) (engine2.TxStatus, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if _, ok := x.txs[[32]byte(id)]; ok {
		return engine2.TxStatus{Known: true, Mined: true, Height: x.w.Height([32]byte(id))}, nil
	}
	return engine2.TxStatus{Known: x.pooled([32]byte(id)) != nil}, nil
}

func (x *world) Transaction(_ context.Context, id chainhash.Hash) (*transaction.Transaction, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if tx := x.txs[[32]byte(id)]; tx != nil {
		return tx, nil
	}
	return x.pooled([32]byte(id)), nil
}

func (x *world) SpentBy(_ context.Context, id chainhash.Hash, vout uint32) (chainhash.Hash, bool, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if by, ok := x.spender[fmt.Sprintf("%s:%d", id, vout)]; ok {
		return chainhash.Hash(by), true, nil
	}
	if x.elsewhere[fmt.Sprintf("%s:%d", id, vout)] {
		return chainhash.Hash{9}, true, nil
	}
	for txid, tx := range x.txs {
		for _, in := range tx.Inputs {
			if in.SourceTXID != nil && *in.SourceTXID == id && in.SourceTxOutIndex == vout {
				return chainhash.Hash(txid), true, nil
			}
		}
	}
	return chainhash.Hash{}, false, nil
}

// coins funds fees with fresh P2PKH coins.
type coins struct {
	k *ec.PrivateKey
	// x hears of each coin (world.late, world.fees)
	x *world
}

// coinSeq numbers every fee coin of the test binary: a coin named by the
// funder's address and a count per funder repeated when a later command's
// funder took a freed one's address (a txn-mempool-conflict in CI).
var coinSeq atomic.Int64

func (c *coins) Fee(context.Context) (mint.Input, *script.Script, error) {
	n := coinSeq.Add(1)
	addr, _ := script.NewAddressFromPublicKey(c.k.PubKey(), true)
	lock, _ := p2pkh.Lock(addr)
	src := transaction.NewTransaction()
	id := chainhash.Hash(sha256.Sum256([]byte(fmt.Sprintf("coin %d", n))))
	u := script.Script{script.Op0}
	src.AddInput(&transaction.TransactionInput{SourceTXID: &id, SequenceNumber: 0xffffffff, UnlockingScript: &u})
	src.AddOutput(&transaction.TransactionOutput{Satoshis: 100000, LockingScript: lock})
	if c.x != nil {
		c.x.mu.Lock()
		c.x.fees++
		if c.x.late {
			c.x.unseen[*src.TxID()] = true
		}
		c.x.mu.Unlock()
	}
	un, _ := p2pkh.Unlock(c.k, nil)
	return mint.Input{Tx: src, Vout: 0, Unlocker: un}, lock, nil
}

func priv(b byte) *ec.PrivateKey {
	k, _ := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{0x30 + b}, 32))
	return k
}

// rig runs the command line against a world, the root a wallet of key 1.
type rig struct {
	t    *testing.T
	x    *world
	home string
}

func newRig(t *testing.T) *rig {
	x := newWorld(t, 2)
	old, oldW := openBackends, openWallet
	t.Cleanup(func() { openBackends, openWallet = old, oldW })
	// Wallet "w:N" is the wallet of priv(N).
	openWallet = func(url string, _ time.Duration) (wallet.Interface, error) {
		var n byte
		if _, err := fmt.Sscanf(url, "w:%d", &n); err != nil {
			return nil, fmt.Errorf("no test wallet %q", url)
		}
		return wallet.NewCompletedProtoWallet(priv(n))
	}
	openBackends = func(_ context.Context, s settings, _ *state2.Journal) (*backends, error) {
		u := s.Wallet
		if u == "" {
			u = "w:1"
		}
		w, err := openWallet(u, 0)
		if err != nil {
			return nil, err
		}
		sp := faultSpends{x, x.w.Spends()}
		return &backends{w: w, net: x, hosts: x.clients(), headers: x.w.Headers(), spends: sp,
			nodes: []spendNode{{spends: sp, tx: worldTx{x}}}, funder: &coins{k: priv(9), x: x}}, nil
	}
	return &rig{t: t, x: x, home: filepath.Join(t.TempDir(), "home")}
}

func (r *rig) run(args ...string) (int, string, string) {
	var o, e bytes.Buffer
	c := run(context.Background(), append([]string{"-home", r.home}, args...), nil, &o, &e, func(string) string { return "" })
	return c, o.String(), e.String()
}

func (r *rig) must(args ...string) string {
	r.t.Helper()
	c, o, e := r.run(args...)
	if c != 0 {
		r.t.Fatalf("borg %v: exit %d\n%s%s", args, c, o, e)
	}
	r.x.blocks(1)
	return o
}

func (r *rig) want(code int, sub string, args ...string) {
	r.t.Helper()
	c, o, e := r.run(args...)
	if c != code || !strings.Contains(o+e, sub) {
		r.t.Fatalf("borg %v: exit %d, want %d with %q\n%s%s", args, c, code, sub, o, e)
	}
}

func key(b byte) string { return fmt.Sprintf("%x", priv(b).PubKey().Compressed()) }

const testHall = "acme_vkqzmtrwxp"

// TestLifecycle: a home, an organization, a group, the bsecret enroll
// approve command (org add -group), removal, signers and close, each read
// back by the reader through two hosts.
func TestLifecycle(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	r.want(exitRefused, "already", "init")
	r.must("org", "create", "acme")
	r.want(exitRefused, "already", "org", "create", "acme")
	if o := r.must("org", "show"); !strings.Contains(o, "name     acme") || !strings.Contains(o, "opaque   true") {
		t.Fatalf("show: %s", o)
	}
	r.must("group", "create", "vault", "-member", key(3))
	// What bsecret enroll approve runs.
	r.must("-hall", testHall, "org", "add", key(4), "-group", "vault", "-expiry", "720h")
	o := r.must("group", "list")
	if !strings.Contains(o, "vault epoch 1") || !strings.Contains(o, key(3)) || !strings.Contains(o, key(4)) {
		t.Fatalf("list after add: %s", o)
	}
	r.want(0, "nothing to do", "org", "add", key(4), "-group", "vault")
	r.must("org", "remove", key(3), "-group", "vault")
	if o := r.must("group", "list"); !strings.Contains(o, "epoch 2") || strings.Contains(o, key(3)) {
		t.Fatalf("list after remove: %s", o)
	}
	r.must("group", "rotate", "vault")
	r.want(exitRefused, "no recovery key", "signer", "add", key(5), "-permission", "borg/revoke/grant")
	r.want(exitRefused, "cannot be undone", "close")
	r.must("org", "remove", key(4))
	if o := r.must("org", "show"); !strings.Contains(o, "roll     1 grants") {
		t.Fatalf("show after offboard: %s", o)
	}
	r.must("close", "-confirm", "CLOSE")
	if o := r.must("org", "show"); !strings.Contains(o, "roll     0 grants") || !strings.Contains(o, "quorum   0") {
		t.Fatalf("show after close: %s", o)
	}
}

// TestSigners: with a recovery key a signer is named and dropped.
func TestSigners(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	r.must("org", "create", "acme", "-recovery", key(2), "-public")
	r.must("signer", "add", key(5), "-permission", "borg/revoke/grant")
	if o := r.must("org", "show"); !strings.Contains(o, "signer   "+key(5)) || !strings.Contains(o, "quorum   1") {
		t.Fatalf("show: %s", o)
	}
	r.want(exitRefused, "already", "signer", "add", key(5), "-permission", "borg/revoke/grant")
	r.must("signer", "drop", key(5))
	if o := r.must("org", "show"); strings.Contains(o, "signer   ") {
		t.Fatalf("show after drop: %s", o)
	}
}

func TestUsage(t *testing.T) {
	r := newRig(t)
	r.want(exitUsage, "no home", "org", "show")
	r.want(exitUsage, "unknown command", "frob")
	r.want(0, "borg dev", "version")
}

// TestUsageNamesEveryGlobalFlag: borg -h lists every global flag the
// command line binds, so none is left for a reader to find in the code.
func TestUsageNamesEveryGlobalFlag(t *testing.T) {
	var s settings
	fs := flag.NewFlagSet("borg", flag.ContinueOnError)
	s.bind(fs)
	fs.Bool("v", false, "")
	fs.VisitAll(func(f *flag.Flag) {
		if !regexp.MustCompile(`(?m)^  -` + regexp.QuoteMeta(f.Name) + `( |$)`).MatchString(usageText) {
			t.Errorf("borg -h does not name -%s", f.Name)
		}
	})
}

// TestUnsentIsIncomplete: a node that has not seen a fee coin's parent yet
// answers missing inputs; the create is journaled, exits 3, and confirm
// sends it again.
func TestUnsentIsIncomplete(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	r.x.unsent = 1
	r.want(exitIncomplete, "Missing inputs", "org", "create", "acme")
	r.must("confirm")
	if o := r.must("org", "show"); !strings.Contains(o, "name     acme") {
		t.Fatalf("show: %s", o)
	}
}

// TestNetwork: -network sets the header source's proof-of-work floor, and
// anything but main, test or regtest is refused.
func TestNetwork(t *testing.T) {
	s := settings{Wallet: "json+http://127.0.0.1:1", HeaderURL: "arcade:http://127.0.0.1:1", Chain: "asset:http://127.0.0.1:1",
		Settle: "rpc:http://127.0.0.1:1/", Hosts: "http://127.0.0.1:1,http://127.0.0.2:1", dir: t.TempDir()}
	s.Network = "regtest"
	b, err := openBackends(context.Background(), s, nil)
	if err != nil {
		t.Fatalf("regtest: %v", err)
	}
	if h, ok := b.headers.(headerChain); !ok || h.c.Network != "regtest" {
		t.Fatalf("regtest: header source network not set")
	}
	s.Network = "bogus"
	_, err = openBackends(context.Background(), s, nil)
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitUsage || !strings.Contains(ee.msg, "network") {
		t.Fatalf("bogus: %v", err)
	}
}

// TestVoidedTreeDropsOrg: a create whose fee coin turns out spent
// elsewhere voids its tree on confirm, and the home forgets the
// organization, so org create may run again.
func TestVoidedTreeDropsOrg(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	r.x.unsent = 1
	r.want(exitIncomplete, "Missing inputs", "org", "create", "acme")
	in := r.x.refused[0].Inputs[0]
	r.x.elsewhere = map[string]bool{fmt.Sprintf("%s:%d", in.SourceTXID, in.SourceTxOutIndex): true}
	r.x.unsent = 1
	r.want(exitIncomplete, "never created", "confirm")
	r.x.elsewhere = nil
	r.must("org", "create", "acme")
}

// TestNetworkNotice: a home off main says so on every command.
func TestNetworkNotice(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "-network", "regtest", "init")
	r.want(exitOK, "network regtest", "-network", "regtest", "confirm")
}

// TestTwinTreeKeepsOrg: a chain tree whose twin (the same effects, other
// unlocking bytes) mined in its place is void but alive through the twin:
// confirm keeps the organization.
func TestTwinTreeKeepsOrg(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	r.x.unsent = 1
	r.want(exitIncomplete, "Missing inputs", "org", "create", "acme")
	tree := r.x.refused[0]
	twin, err := transaction.NewTransactionFromBytes(tree.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	u := append(script.Script{script.Op0, script.OpDROP}, *twin.Inputs[0].UnlockingScript...)
	twin.Inputs[0].UnlockingScript = &u
	r.x.mu.Lock()
	r.x.txs[borgrec.Txid(twin)] = twin
	r.x.w.Mine(twin, r.x.w.Tip+1)
	r.x.mu.Unlock()
	in := tree.Inputs[0]
	r.x.spender = map[string][32]byte{fmt.Sprintf("%s:%d", in.SourceTXID, in.SourceTxOutIndex): borgrec.Txid(twin)}
	r.x.unsent = 1
	_, o, e := r.run("confirm")
	if strings.Contains(o+e, "never created") {
		t.Fatalf("confirm dropped an organization whose tree has a live twin:\n%s%s", o, e)
	}
	s, err := readSettings(r.home)
	if err != nil || s.Orgs[testHall] == "" {
		t.Fatalf("organization gone: %v %v", s.Orgs, err)
	}
}

// TestRestoreFindsOrg: a fresh home on the same wallet finds its
// organization through the hosts; with two under the wallet it refuses
// until -name narrows to one.
func TestRestoreFindsOrg(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	r.must("org", "create", "acme")
	r.home = filepath.Join(t.TempDir(), "restored")
	r.must("-hall", testHall, "init")
	r.want(exitOK, "found the organization", "org", "show")
	r.want(exitOK, "name     acme", "org", "show")
	r.home = filepath.Join(t.TempDir(), "other")
	r.must("-hall", testHall, "init")
	r.must("org", "create", "beta")
	r.home = filepath.Join(t.TempDir(), "third")
	r.must("-hall", testHall, "init")
	r.want(exitRefused, "roots 2 organizations", "org", "show")
	r.want(exitOK, "name     beta", "org", "show", "-name", "beta")
}

// TestRestoreNotMadeByWallet: a recovery token names any root it likes
// without that key's signature (spec 8), so another wallet can put an
// organization under this wallet's key. Discovery records only one this
// wallet made (its seq 0 token's root): one made by another key is listed
// and never recorded on its own, and cannot crowd out the wallet's own.
func TestRestoreNotMadeByWallet(t *testing.T) {
	r := newRig(t)
	// another wallet (w:5) makes an organization named acme with a
	// recovery key it holds (w:6), then recovers it to this wallet's key
	r.home = filepath.Join(t.TempDir(), "other")
	r.must("-wallet", "w:5", "-hall", testHall, "init")
	planted := originOf(t, r.must("-wallet", "w:5", "org", "create", "acme", "-recovery", key(6)))
	r.must("-wallet", "w:5", "org", "recover", "-recovery-wallet", "w:6", "-to-wallet", "w:1")
	r.x.blocks(borgrec.RecoveryConfirmations)

	// this wallet (w:1), restored: the planted one alone is never recorded
	r.home = filepath.Join(t.TempDir(), "restored")
	r.must("-hall", testHall, "init")
	for _, args := range [][]string{nil, {"-name", "acme"}} {
		c, o, e := r.run(append([]string{"org", "show"}, args...)...)
		if c != exitRefused || !strings.Contains(e, "that this wallet made") ||
			!strings.Contains(e, fmt.Sprintf("%x acme (made by key %s)", planted, key(5))) {
			t.Fatalf("org show %v, planted only: exit %d\n%s%s", args, c, o, e)
		}
		if s, err := readSettings(r.home); err != nil || len(s.Orgs) != 0 {
			t.Fatalf("planted only: recorded %v %v", s.Orgs, err)
		}
	}

	// the wallet's own acme: recorded, the planted one named, not followed
	r.home = filepath.Join(t.TempDir(), "own")
	r.must("-hall", testHall, "init")
	own := originOf(t, r.must("org", "create", "acme"))
	r.home = filepath.Join(t.TempDir(), "restored2")
	r.must("-hall", testHall, "init")
	c, o, e := r.run("org", "show", "-name", "acme")
	if c != exitOK || !strings.Contains(e, fmt.Sprintf("found the organization %x", own)) || !strings.Contains(e, "not followed") {
		t.Fatalf("own and planted: exit %d\n%s%s", c, o, e)
	}
	if s, err := readSettings(r.home); err != nil || s.Orgs[testHall] != hex.EncodeToString(own[:]) {
		t.Fatalf("recorded %v %v, want %x", s.Orgs, err, own)
	}

	// an explicit choice follows the planted one only on -yes, saying who
	// made it
	r.home = filepath.Join(t.TempDir(), "chosen")
	r.must("-hall", testHall, "init")
	ph := hex.EncodeToString(planted[:])
	r.want(exitRefused, "made by key "+key(5)+"): whoever holds its recovery key can recover it away", "org", "use", ph)
	if s, err := readSettings(r.home); err != nil || len(s.Orgs) != 0 {
		t.Fatalf("org use without -yes: recorded %v %v", s.Orgs, err)
	}
	r.want(exitOK, "not made by this wallet (made by key "+key(5)+")", "org", "use", "-yes", ph)
	if s, err := readSettings(r.home); err != nil || s.Orgs[testHall] != ph {
		t.Fatalf("org use -yes: recorded %v %v", s.Orgs, err)
	}
	// the wallet's own needs no -yes
	r.home = filepath.Join(t.TempDir(), "chosen-own")
	r.must("-hall", testHall, "init")
	c, o, e = r.run("org", "use", hex.EncodeToString(own[:]))
	if c != exitOK || strings.Contains(o+e, "not made by this wallet") {
		t.Fatalf("org use own: exit %d\n%s%s", c, o, e)
	}
}

// TestRestoreHandedOver: an organization another wallet made and handed
// over to this wallet's key is rooted at the key but not made by it, so a
// restored home refuses it like a planted one, and org use takes -yes.
func TestRestoreHandedOver(t *testing.T) {
	r := newRig(t)
	r.home = filepath.Join(t.TempDir(), "other")
	r.must("-wallet", "w:5", "-hall", testHall, "init")
	given := originOf(t, r.must("-wallet", "w:5", "org", "create", "acme"))
	r.must("-wallet", "w:5", "org", "handover", "-to-wallet", "w:1")
	r.x.blocks(1)

	r.home = filepath.Join(t.TempDir(), "restored")
	r.must("-hall", testHall, "init")
	c, o, e := r.run("org", "show", "-name", "acme")
	if c != exitRefused || !strings.Contains(e, "that this wallet made") ||
		!strings.Contains(e, fmt.Sprintf("%x acme (made by key %s)", given, key(5))) {
		t.Fatalf("handed over: exit %d\n%s%s", c, o, e)
	}
	if s, err := readSettings(r.home); err != nil || len(s.Orgs) != 0 {
		t.Fatalf("handed over: recorded %v %v", s.Orgs, err)
	}
	r.want(exitRefused, "give -yes", "org", "use", hex.EncodeToString(given[:]))
	r.want(exitOK, "as its root", "org", "use", "-yes", hex.EncodeToString(given[:]))
}

// TestRestoreMakerNotShown: a read whose path lacks the seq 0 token shows
// no maker; discovery never records such an organization, and org use
// takes -yes for it, as for one another key made.
func TestRestoreMakerNotShown(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	own := originOf(t, r.must("org", "create", "acme"))
	t.Cleanup(func() { creatorOf = (*reader.Org).Creator })
	creatorOf = func(*reader.Org) ([]byte, bool) { return nil, false }

	r.home = filepath.Join(t.TempDir(), "restored")
	r.must("-hall", testHall, "init")
	for _, args := range [][]string{nil, {"-name", "acme"}} {
		c, o, e := r.run(append([]string{"org", "show"}, args...)...)
		if c != exitRefused || !strings.Contains(e, fmt.Sprintf("%x acme (maker not shown)", own)) {
			t.Fatalf("org show %v, maker not shown: exit %d\n%s%s", args, c, o, e)
		}
		if s, err := readSettings(r.home); err != nil || len(s.Orgs) != 0 {
			t.Fatalf("maker not shown: recorded %v %v", s.Orgs, err)
		}
	}
	r.want(exitRefused, "(maker not shown): whoever holds its recovery key", "org", "use", hex.EncodeToString(own[:]))
	r.want(exitOK, "not made by this wallet (maker not shown)", "org", "use", "-yes", hex.EncodeToString(own[:]))
}

// originOf is the origin a command printed.
func originOf(t *testing.T, out string) [borgrec.OriginLen]byte {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "origin" {
			b, err := hex.DecodeString(f[1])
			if err == nil && len(b) == borgrec.OriginLen {
				return [borgrec.OriginLen]byte(b)
			}
		}
	}
	t.Fatalf("no origin in %s", out)
	return [borgrec.OriginLen]byte{}
}

// TestRestoreReadFailsRecordsNothing: two organizations of one name
// under the wallet, the old one made more than retentionDepth blocks ago.
// An origin whose read fails stops discovery (exit 3, nothing recorded),
// unless -name is given, exactly one readable origin has the name, the
// read failed at the spend source, and the node is shown to have pruned
// the origin: a 404 for its spend and for its transaction, while it
// serves a transaction of its chain that a host proves that deep (the
// spender, or a later token when the spender is pruned too) and the
// readable match's tip. Then the pruned origin may still be a live
// organization, so nothing is recorded either: exit 1, naming the
// readable origin and the pruned ones, and borg org use ORIGIN follows
// the operator's choice. Every other case is exit 3: a home must never
// record the other origin for good because of a read that may pass. Two
// readable matches are refused, as ever.
func TestRestoreReadFailsRecordsNothing(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	old := originOf(t, r.must("org", "create", "acme"))
	r.must("group", "create", "team")
	r.x.blocks(retentionDepth + 1)
	// shallow first: the live tip mined after it, so only depth tells
	r.home = filepath.Join(t.TempDir(), "shallow")
	r.must("-hall", testHall, "init")
	shallow := originOf(t, r.must("org", "create", "beta"))
	r.x.blocks(1)
	r.home = filepath.Join(t.TempDir(), "second")
	r.must("-hall", testHall, "init")
	live := originOf(t, r.must("org", "create", "acme"))
	first, err := r.x.w.Spends().Spend(context.Background(), old)
	if err != nil || !first.Spent {
		t.Fatalf("the old origin's spender: %+v %v", first, err)
	}
	notFound := fmt.Errorf("%w: %w", nodeapi.ErrSpendUnknown, &nodeapi.HTTPError{Method: "GET", Path: "/api/v1/utxos/x/json", Status: 404, Body: "NOT_FOUND"})
	timeout := errors.New("host timeout")
	t.Cleanup(func() { r.x.spendFault, r.x.txGone, r.x.txDown, r.x.txErr = nil, nil, false, nil })
	gone := map[[32]byte]bool{[32]byte(old[:32]): true}
	second, err := r.x.w.Spends().Spend(context.Background(), borgrec.Outpoint(first.Txid, borgrec.VoutToken))
	if err != nil || !second.Spent {
		t.Fatalf("the old chain's second token: %+v %v", second, err)
	}
	spenderGone := map[[32]byte]bool{[32]byte(old[:32]): true, first.Txid: true}
	historyGone := map[[32]byte]bool{[32]byte(old[:32]): true, first.Txid: true, second.Txid: true}
	liveFirst, err := r.x.w.Spends().Spend(context.Background(), live)
	if err != nil || !liveFirst.Spent {
		t.Fatalf("the live origin's spender: %+v %v", liveFirst, err)
	}
	// the live organization is one token: its token output unspent
	if tip, err := r.x.w.Spends().Spend(context.Background(), borgrec.Outpoint(liveFirst.Txid, borgrec.VoutToken)); err != nil || tip.Spent {
		t.Fatalf("the live tip is not the origin's spender: %+v %v", tip, err)
	}
	tipGone := map[[32]byte]bool{[32]byte(old[:32]): true, liveFirst.Txid: true}
	type faults = map[[borgrec.OriginLen]byte]error
	for _, c := range []struct {
		why   string
		fault faults
		gone  map[[32]byte]bool
		down  bool
		args  []string
	}{
		{"a transient error on the old origin", faults{old: timeout}, gone, false, []string{"-name", "acme"}},
		{"a transient error on the live origin, the old one readable", faults{live: timeout}, nil, false, []string{"-name", "acme"}},
		{"a 404 on the shallow live origin", faults{live: notFound}, nil, false, []string{"-name", "acme"}},
		{"a 404 on the old origin's spend, its transaction still served", faults{old: notFound}, nil, false, []string{"-name", "acme"}},
		{"a 404 on the old origin's spend, its transaction fetch a 500", faults{old: notFound}, nil, false, []string{"-name", "acme", "-tx-err"}},
		{"a 404 on the old origin's spend, its transaction fetch timing out", faults{old: notFound}, nil, false, []string{"-name", "acme", "-tx-timeout"}},
		{"a 404 on the old origin from a node that serves nothing", faults{old: notFound}, gone, true, []string{"-name", "acme"}},
		{"a 404 on the old origin from a node that does not serve the live tip", faults{old: notFound}, tipGone, false, []string{"-name", "acme"}},
		{"a 404 on an origin not past retention, its transaction gone", faults{old: notFound, shallow: notFound}, map[[32]byte]bool{[32]byte(old[:32]): true, [32]byte(shallow[:32]): true}, false, []string{"-name", "acme"}},
		{"a pruned origin without -name", faults{old: notFound}, gone, false, nil},
		{"every origin unread", faults{old: notFound, live: timeout}, gone, false, []string{"-name", "acme"}},
	} {
		r.home = filepath.Join(t.TempDir(), "restored")
		r.must("-hall", testHall, "init")
		r.x.spendFault, r.x.txGone, r.x.txDown, r.x.txErr = c.fault, c.gone, c.down, nil
		args := c.args
		if n := len(args); n > 0 && strings.HasPrefix(args[n-1], "-tx-") {
			// the origin's transaction answered with an error not a 404
			txErr := error(&nodeapi.HTTPError{Method: "GET", Path: "/api/v1/tx/x", Status: 500, Body: "internal"})
			if args[n-1] == "-tx-timeout" {
				txErr = context.DeadlineExceeded
			}
			r.x.txErr = map[[32]byte]error{[32]byte(old[:32]): txErr}
			args = args[:n-1]
		}
		r.want(exitIncomplete, "this home has no organization", append([]string{"org", "show"}, args...)...)
		if s, err := readSettings(r.home); err != nil || len(s.Orgs) != 0 {
			t.Fatalf("%s: recorded %v %v", c.why, s.Orgs, err)
		}
	}

	// the old origin pruned, the rest of its chain served or pruned too
	// (the lab shows both): skipped, the live one kept
	for _, g := range []map[[32]byte]bool{gone, spenderGone, historyGone} {
		r.home = filepath.Join(t.TempDir(), "restored")
		r.must("-hall", testHall, "init")
		r.x.spendFault, r.x.txGone, r.x.txDown, r.x.txErr = faults{old: notFound}, g, false, nil
		c, o, e := r.run("org", "show", "-name", "acme")
		if c != exitRefused || !strings.Contains(e, fmt.Sprintf("the one readable organization named acme is %x", live)) ||
			!strings.Contains(e, fmt.Sprintf("%x acme (readable, made by this wallet)", live)) ||
			!strings.Contains(e, fmt.Sprintf("%x (pruned)", old)) || !strings.Contains(e, "borg org use ORIGIN") {
			t.Fatalf("org show -name acme past a pruned origin: exit %d\n%s%s", c, o, e)
		}
		if s, err := readSettings(r.home); err != nil || len(s.Orgs) != 0 {
			t.Fatalf("past a pruned origin: recorded %v %v", s.Orgs, err)
		}
		// the operator's choice
		r.want(exitOK, "as its root", "org", "use", hex.EncodeToString(live[:]))
		if s, err := readSettings(r.home); err != nil || s.Orgs[testHall] != hex.EncodeToString(live[:]) {
			t.Fatalf("org use: recorded %v %v, want %x", s.Orgs, err, live)
		}
	}

	// an acme planted under this wallet's key (recovered to it) as well:
	// with the live one readable, the refusal lists this wallet's own,
	// then the planted one with its maker, then the pruned origin
	r.x.spendFault, r.x.txGone = nil, nil
	r.home = filepath.Join(t.TempDir(), "other")
	r.must("-wallet", "w:5", "-hall", testHall, "init")
	planted := originOf(t, r.must("-wallet", "w:5", "org", "create", "acme", "-recovery", key(6)))
	r.must("-wallet", "w:5", "org", "recover", "-recovery-wallet", "w:6", "-to-wallet", "w:1")
	r.x.blocks(borgrec.RecoveryConfirmations)
	r.home = filepath.Join(t.TempDir(), "restored")
	r.must("-hall", testHall, "init")
	r.x.spendFault, r.x.txGone = faults{old: notFound}, gone
	c, o, e := r.run("org", "show", "-name", "acme")
	iOwn := strings.Index(e, fmt.Sprintf("%x acme (readable, made by this wallet)", live))
	iPlanted := strings.Index(e, fmt.Sprintf("%x acme (readable, made by key %s)", planted, key(5)))
	iPruned := strings.Index(e, fmt.Sprintf("%x (pruned)", old))
	if c != exitRefused || iOwn < 0 || iPlanted < iOwn || iPruned < iPlanted {
		t.Fatalf("planted and pruned: exit %d\n%s%s", c, o, e)
	}
	// without this wallet's own readable, the planted one proves nothing
	// about the unread origins: a retry (exit 3), never the not-made
	// refusal
	r.x.spendFault, r.x.txGone = faults{old: notFound, live: notFound}, map[[32]byte]bool{[32]byte(old[:32]): true, [32]byte(live[:32]): true}
	c, o, e = r.run("org", "show", "-name", "acme")
	if c != exitIncomplete || strings.Contains(e, "that this wallet made") {
		t.Fatalf("planted, the rest unread: exit %d\n%s%s", c, o, e)
	}
	if s, err := readSettings(r.home); err != nil || len(s.Orgs) != 0 {
		t.Fatalf("planted and pruned: recorded %v %v", s.Orgs, err)
	}

	// two readable origins of the name: refused, pruned one or not
	r.x.spendFault, r.x.txGone = nil, nil
	r.home = filepath.Join(t.TempDir(), "third")
	r.must("-hall", testHall, "init")
	r.must("org", "create", "acme")
	r.home = filepath.Join(t.TempDir(), "restored")
	r.must("-hall", testHall, "init")
	r.x.spendFault, r.x.txGone = faults{old: notFound}, gone
	r.want(exitRefused, "name one with org show -name", "org", "show", "-name", "acme")
	if s, err := readSettings(r.home); err != nil || len(s.Orgs) != 0 {
		t.Fatalf("two matches: recorded %v %v", s.Orgs, err)
	}
	r.x.spendFault, r.x.txGone = nil, nil
}

// TestRestoreRetentionBoundary: an origin whose spender is 2015 blocks
// below the header tip is not past retention (exit 3); at 2016 it is
// (exit 1: proven pruned, the operator chooses).
func TestRestoreRetentionBoundary(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	old := originOf(t, r.must("org", "create", "acme"))
	r.home = filepath.Join(t.TempDir(), "live")
	r.must("-hall", testHall, "init")
	live := originOf(t, r.must("org", "create", "acme"))
	ctx := context.Background()
	sp, err := r.x.w.Spends().Spend(ctx, old)
	if err != nil || !sp.Spent {
		t.Fatalf("the old origin's spender: %+v %v", sp, err)
	}
	h := r.x.w.Height(sp.Txid)
	if h == 0 {
		t.Fatalf("spender not mined")
	}
	notFound := fmt.Errorf("%w: %w", nodeapi.ErrSpendUnknown, &nodeapi.HTTPError{Method: "GET", Path: "/api/v1/utxos/x/json", Status: 404, Body: "NOT_FOUND"})
	t.Cleanup(func() { r.x.spendFault, r.x.txGone = nil, nil })
	r.x.spendFault = map[[borgrec.OriginLen]byte]error{old: notFound}
	r.x.txGone = map[[32]byte]bool{[32]byte(old[:32]): true}
	r.home = filepath.Join(t.TempDir(), "at2015")
	r.must("-hall", testHall, "init")
	if r.x.w.Tip > h+retentionDepth-1 {
		t.Fatalf("spender at %d, tip %d", h, r.x.w.Tip)
	}
	r.x.blocks(h + retentionDepth - 1 - r.x.w.Tip)
	if r.x.w.Tip-h != retentionDepth-1 {
		t.Fatalf("depth %d", r.x.w.Tip-h)
	}
	r.want(exitIncomplete, "this home has no organization", "org", "show", "-name", "acme")
	r.x.blocks(1)
	c, o, e := r.run("org", "show", "-name", "acme")
	if c != exitRefused || !strings.Contains(e, fmt.Sprintf("named acme is %x", live)) {
		t.Fatalf("at depth %d: exit %d\n%s%s", r.x.w.Tip-h, c, o, e)
	}
}

// TestRestoreLiveTipOlder: the old origin pruned, but the live
// organization's tip mined before the old origin's spender. The node
// serving that tip shows nothing of the blocks after it: exit 3, nothing
// recorded. Mined after, the old origin is proven pruned (exit 1, the
// operator chooses).
func TestRestoreLiveTipOlder(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	live := originOf(t, r.must("org", "create", "acme"))
	liveHome := r.home
	r.x.blocks(5)
	r.home = filepath.Join(t.TempDir(), "old")
	r.must("-hall", testHall, "init")
	old := originOf(t, r.must("org", "create", "acme"))
	r.x.blocks(retentionDepth + 1)
	ctx := context.Background()
	a, err := r.x.w.Spends().Spend(ctx, live)
	if err != nil || !a.Spent {
		t.Fatalf("the live origin's spender: %+v %v", a, err)
	}
	b, err := r.x.w.Spends().Spend(ctx, old)
	if err != nil || !b.Spent || r.x.w.Height(a.Txid) == 0 || r.x.w.Height(a.Txid) >= r.x.w.Height(b.Txid) {
		t.Fatalf("want the live tip mined below the old spender: %d %d %v", r.x.w.Height(a.Txid), r.x.w.Height(b.Txid), err)
	}
	notFound := fmt.Errorf("%w: %w", nodeapi.ErrSpendUnknown, &nodeapi.HTTPError{Method: "GET", Path: "/api/v1/utxos/x/json", Status: 404, Body: "NOT_FOUND"})
	t.Cleanup(func() { r.x.spendFault, r.x.txGone = nil, nil })
	r.x.spendFault = map[[borgrec.OriginLen]byte]error{old: notFound}
	r.x.txGone = map[[32]byte]bool{[32]byte(old[:32]): true}
	r.home = filepath.Join(t.TempDir(), "restored")
	r.must("-hall", testHall, "init")
	r.want(exitIncomplete, "this home has no organization", "org", "show", "-name", "acme")
	if s, err := readSettings(r.home); err != nil || len(s.Orgs) != 0 {
		t.Fatalf("recorded %v %v", s.Orgs, err)
	}

	// a step on the live organization, mined after the old spender
	r.home = liveHome
	r.must("group", "create", "team")
	r.x.blocks(1)
	r.home = filepath.Join(t.TempDir(), "restored2")
	r.must("-hall", testHall, "init")
	c, o, e := r.run("org", "show", "-name", "acme")
	if c != exitRefused || !strings.Contains(e, fmt.Sprintf("named acme is %x", live)) {
		t.Fatalf("live tip mined after: exit %d\n%s%s", c, o, e)
	}
}

// TestRotateEvery: a new group's record carries the epoch age limit of
// 4,320 blocks unless -rotate-every says otherwise (0 for none), the value
// carries across epochs (rotate-on-join, rotate, replace), group rotate
// -rotate-every changes it, and org show warns as an epoch nears or passes
// its limit; each is read back from the hosts by org show.
func TestRotateEvery(t *testing.T) {
	r := newRig(t)
	r.must("-hall", testHall, "init")
	r.must("org", "create", "acme")
	r.must("group", "create", "dflt", "-member", key(3))
	r.must("group", "create", "short", "-member", key(3), "-rotate-every", "144")
	r.must("group", "create", "none", "-member", key(3), "-rotate-every", "0")
	r.want(exitUsage, "0 to 4294967295", "group", "create", "big", "-rotate-every", "4294967296")
	r.want(exitUsage, "0 to 4294967295", "group", "rotate", "dflt", "-rotate-every", "-1")
	r.want(exitUsage, "reserved", "group", "create", principalchain.IndexGroupName)
	show := func(want map[string]string) string {
		t.Helper()
		o := r.must("org", "show")
		for name, w := range want {
			var l string
			for x := range strings.SplitSeq(o, "\n") {
				if strings.HasPrefix(x, "group ") && strings.Contains(x, " "+name+" epoch ") {
					l = x
				}
			}
			if !strings.Contains(l, w) {
				t.Fatalf("%s: %q, want %q\n%s", name, l, w, o)
			}
		}
		return o
	}
	o := show(map[string]string{"dflt": "epoch 0, 2 members, epoch age limit 4320 blocks, the epoch ",
		"short": "epoch 0, 2 members, epoch age limit 144 blocks",
		"none":  "epoch 0, 2 members, no epoch age limit; set one with borg group rotate "})
	if strings.Contains(o, "ALERT") {
		t.Fatalf("an alert on fresh groups:\n%s", o)
	}
	// A new epoch keeps the value: rotate-on-join (org add), a rotation,
	// and a replace (from the record before the tip); a rotation with the
	// flag changes it.
	r.must("org", "add", key(4), "-group", "short")
	r.must("group", "rotate", "short")
	r.must("group", "replace", "short")
	r.must("group", "rotate", "none", "-rotate-every", "4320")
	show(map[string]string{"dflt": "epoch 0, 2 members, epoch age limit 4320 blocks",
		"short": "epoch 3, 3 members, epoch age limit 144 blocks",
		"none":  "epoch 1, 2 members, epoch age limit 4320 blocks"})
	// Within a tenth of the limit: rotation due; past it: overdue.
	r.must("group", "rotate", "short", "-rotate-every", "20")
	r.x.blocks(17)
	if o := r.must("org", "show"); !strings.Contains(o, "ALERT    rotation due: group ") || !strings.Contains(o, "(short) epoch 4 is 18 blocks old, its age limit is 20: senders refuse it in 2 blocks") {
		t.Fatalf("no rotation due:\n%s", o)
	}
	r.x.blocks(2)
	if o := r.must("org", "show"); !strings.Contains(o, "ALERT    rotation overdue: group ") || !strings.Contains(o, "(short) epoch 4 is 21 blocks old, past its age limit of 20") {
		t.Fatalf("no rotation overdue:\n%s", o)
	}
	r.must("group", "rotate", "-all", "-rotate-every", "0")
	o = r.must("org", "show")
	for _, name := range []string{"dflt", "short", "none"} {
		if !strings.Contains(o, " "+name+" epoch ") || strings.Contains(o, "ALERT") {
			t.Fatalf("after rotate -all -rotate-every 0:\n%s", o)
		}
	}
	if strings.Count(o, "no epoch age limit; set one") != 3 {
		t.Fatalf("after rotate -all -rotate-every 0:\n%s", o)
	}
}

// TestRotateEveryIndexGroup: group rotate -all -rotate-every leaves the
// index group's age limit alone (none, by design); naming the group sets it.
func TestRotateEveryIndexGroup(t *testing.T) {
	v := uint64(4320)
	idx := &borgrec.Group{Name: principalchain.IndexGroupName}
	team := &borgrec.Group{Name: "team"}
	if rotateEveryFor(true, idx, &v) != nil || rotateEveryFor(true, team, &v) != &v || rotateEveryFor(false, idx, &v) != &v {
		t.Fatal("rotateEveryFor")
	}
	if rotateEveryFor(false, team, nil) != nil {
		t.Fatal("rotateEveryFor without the flag")
	}
}
