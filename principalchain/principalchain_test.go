package principalchain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/template/p2pkh"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/bcommon/contextkey"
	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/principal"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/borgtest"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/internal/readertest"
	"github.com/lightwebinc/borg/internal/state2"
	"github.com/lightwebinc/borg/reader"
)

var fees = mint.Fees{SatPerByte: 1, Floor: 20}

// world is a local chain and its hosts: every broadcast mined in a block
// of its own, every carrier published, the HTTP hosts synced after each.
type world struct {
	mu    sync.Mutex
	w     *readertest.World
	hosts []*borgtest.HTTPHost
	txs   map[[32]byte]*transaction.Transaction
	// hide, when set, keeps the hosts' index as it is (they lag).
	hide bool
	// hold, when set, keeps what is broadcast in the mempool until mine.
	hold bool
	pool []*transaction.Transaction
	// late, while set, keeps every new fee coin from the node until see:
	// a wallet's payment not yet there. A transaction spending one, or a
	// transaction the node answered so, is "missing inputs".
	late   bool
	unseen map[chainhash.Hash]bool
}

// coin is a fee coin made: the node has it unless late.
func (x *world) coin(id chainhash.Hash) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.late {
		x.unseen[id] = true
	}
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
		if in.SourceTXID == nil {
			continue
		}
		if x.unseen[*in.SourceTXID] {
			return true
		}
	}
	return false
}

// pooled is the held transaction id, or nil.
func (x *world) pooled(id [32]byte) *transaction.Transaction {
	for _, tx := range x.pool {
		if borgrec.Txid(tx) == id {
			return tx
		}
	}
	return nil
}

// mine mines the mempool, a block each, in the order it was sent.
func (x *world) mine() {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, tx := range x.pool {
		x.txs[borgrec.Txid(tx)] = tx
		x.w.Mine(tx, x.w.Tip+1)
	}
	x.pool = nil
	x.sync()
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
	// a token too: the hosts take it only mined (readertest.World.Submit)
	if err := x.w.Submit(tx, sources...); err != nil {
		return fmt.Errorf("%w: %w", engine2.ErrRefused, err)
	}
	x.sync()
	return nil
}

func (x *world) Status(_ context.Context, id chainhash.Hash) (TxStatus, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if _, ok := x.txs[[32]byte(id)]; ok {
		return TxStatus{Known: true, Mined: true, Height: x.w.Height([32]byte(id))}, nil
	}
	return TxStatus{Known: x.pooled([32]byte(id)) != nil}, nil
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
	mu sync.Mutex
	k  *ec.PrivateKey
	n  int
	// x, when set, hears of each coin (world.late)
	x *world
	// fail, when set, is the answer to every call from the failAt-th on
	fail   error
	failAt int
}

func (c *coins) Fee(context.Context) (mint.Input, *script.Script, error) {
	c.mu.Lock()
	if c.fail != nil && c.n+1 >= c.failAt {
		c.mu.Unlock()
		return mint.Input{}, nil, c.fail
	}
	c.n++
	n := c.n
	c.mu.Unlock()
	addr, _ := script.NewAddressFromPublicKey(c.k.PubKey(), true)
	lock, _ := p2pkh.Lock(addr)
	src := transaction.NewTransaction()
	id := chainhash.Hash(sha256.Sum256([]byte(fmt.Sprintf("coin %p %d", c, n))))
	u := script.Script{script.Op0}
	src.AddInput(&transaction.TransactionInput{SourceTXID: &id, SequenceNumber: 0xffffffff, UnlockingScript: &u})
	src.AddOutput(&transaction.TransactionOutput{Satoshis: 100000, LockingScript: lock})
	if c.x != nil {
		c.x.coin(*src.TxID())
	}
	un, _ := p2pkh.Unlock(c.k, nil)
	return mint.Input{Tx: src, Vout: 0, Unlocker: un}, lock, nil
}

func priv(b byte) *ec.PrivateKey {
	k, _ := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{0x30 + b}, 32))
	return k
}

func newChain(t *testing.T, x *world) *Chain {
	t.Helper()
	c, err := New(Options{Journal: filepath.Join(t.TempDir(), "spine.jsonl"), Funder: &coins{k: priv(9)}, Fees: fees, Net: x,
		Hosts: x.clients(), Headers: x.w.Headers(), Spends: x.w.Spends()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Shut() })
	return c
}

func rootKey(t *testing.T, b byte) *contextkey.Key {
	t.Helper()
	k := priv(b)
	return &contextkey.Key{Public: k.PubKey(), Private: k}
}

// walletRoot is a root key with a wallet and no private key: every root
// operation goes through BRC-100 calls.
func walletRoot(t *testing.T, b byte) *contextkey.Key {
	t.Helper()
	k := priv(b)
	pw, err := wallet.NewProtoWallet(wallet.ProtoWalletArgs{Type: wallet.ProtoWalletArgsTypePrivateKey, PrivateKey: k})
	if err != nil {
		t.Fatal(err)
	}
	return &contextkey.Key{Wallet: &bwallet.Embedded{ProtoWallet: pw, Originator: "test"}, Public: k.PubKey()}
}

const hall = "principal_hall_vkqzmtrwxp"

func only(t *testing.T, a principal.Answer, o principal.Origin) principal.Candidate {
	t.Helper()
	for _, c := range a.Candidates {
		if c.Origin == o {
			return c
		}
	}
	t.Fatalf("origin %s not in %+v", o, a)
	return principal.Candidate{}
}

// TestMintAdmitClose: the chain's whole life through the adapter, read
// back by borg's reader through two HTTP hosts.
func TestMintAdmitClose(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	c := newChain(t, x)
	root, rec, d1, d2 := rootKey(t, 1), priv(2).PubKey(), priv(3).PubKey(), priv(4).PubKey()

	a, err := c.Origins(ctx, hall, root.Public, d1)
	if err != nil || len(a.Candidates) != 0 || a.Hosts != 2 {
		t.Fatalf("before mint: %+v %v", a, err)
	}
	o, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: rec, Device: d1})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	x.blocks(1)
	a, err = c.Origins(ctx, hall, root.Public, d1)
	if err != nil || a.Hosts != 2 {
		t.Fatalf("after mint: %+v %v", a, err)
	}
	m := only(t, a, o)
	if !m.FirstUse || m.Closed || m.Members != 1 || m.Tokens != 1 || !m.HasDevice || m.Depth < 1 {
		t.Fatalf("minted: %+v", m)
	}
	if k, err := c.Root(ctx, hall, o); err != nil || !k.IsEqual(root.Public) {
		t.Fatalf("root: %v %v", k, err)
	}
	if p, ok, err := c.Position(ctx, hall, o, d1); err != nil || !ok || p != 0 {
		t.Fatalf("position: %d %v %v", p, ok, err)
	}
	if _, ok, _ := c.Position(ctx, hall, o, d2); ok {
		t.Fatal("an unadmitted device is a signer")
	}

	if err := c.Admit(ctx, hall, o, root, d2); err != nil {
		t.Fatalf("admit: %v", err)
	}
	x.blocks(1)
	if err := c.Admit(ctx, hall, o, root, d2); err != nil {
		t.Fatalf("admit again: %v", err)
	}
	a, _ = c.Origins(ctx, hall, root.Public, d2)
	m = only(t, a, o)
	if m.FirstUse || m.Members != 2 || m.Tokens != 2 || !m.HasDevice {
		t.Fatalf("admitted: %+v", m)
	}
	p1, ok1, _ := c.Position(ctx, hall, o, d1)
	p2, ok2, _ := c.Position(ctx, hall, o, d2)
	if !ok1 || !ok2 || p1 == p2 {
		t.Fatalf("positions %d %v, %d %v", p1, ok1, p2, ok2)
	}
	org, err := x.w.Reader().Read(ctx, hall, [borgrec.OriginLen]byte(o))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []*ec.PublicKey{d1, d2} {
		if ok, err := org.Member(ctx, d.Compressed()); err != nil || !ok {
			t.Fatalf("device %x not a member: %v", d.Compressed(), err)
		}
	}

	// the index group holds both devices, in the epoch Mint began
	gid, st, err := indexGroup(ctx, org)
	if err != nil || !st.Holds(d1.Compressed()) || !st.Holds(d2.Compressed()) || st.Tip.Epoch != 0 || st.Tip.Seq != 1 {
		t.Fatalf("index group %x: %+v %v", gid, st, err)
	}
	cust, _ := borgrec.CustodyKey(root.Public.Compressed())
	if !st.Holds(cust) {
		t.Fatal("the custody key is not a member")
	}

	// Commit: the first device seals, the second reads it, and commits
	// on top; each reads the union
	e1 := principal.Entry{App: "bweb", Unit: "site-a", Key: d1.Compressed(), Label: "Site A", Added: 1}
	e2 := principal.Entry{App: "bdns", Unit: "zone-b", Key: d2.Compressed(), Label: "Zone B", Added: 2}
	if err := c.Commit(ctx, hall, o, priv(3), []principal.Entry{e1}); err != nil {
		t.Fatalf("commit by the first device: %v", err)
	}
	x.blocks(1)
	if got, err := c.Index(ctx, hall, o, priv(4)); err != nil || len(got) != 1 || got[0].Unit != "site-a" {
		t.Fatalf("the second device reads %+v %v", got, err)
	}
	if err := c.Commit(ctx, hall, o, priv(4), []principal.Entry{e2}); err != nil {
		t.Fatalf("commit by the second device: %v", err)
	}
	x.blocks(1)
	got, err := c.Index(ctx, hall, o, priv(3))
	if err != nil || len(got) != 2 || got[0].App != "bdns" || got[1].App != "bweb" {
		t.Fatalf("the union %+v %v", got, err)
	}
	if err := c.Commit(ctx, hall, o, priv(5), []principal.Entry{e1}); err == nil {
		t.Fatal("a commit by a key that is no signer")
	}
	if err := c.Commit(ctx, hall, o, priv(3), nil); err != nil {
		t.Fatalf("an empty commit: %v", err)
	}
	if _, err := c.Index(ctx, hall, o, priv(5)); err != nil {
		t.Fatalf("a stranger reads: %v", err)
	}
	if got, _ := c.Index(ctx, hall, o, priv(5)); len(got) != 0 {
		t.Fatal("a stranger opens the index")
	}

	if err := c.Close(ctx, hall, o, root); err != nil {
		t.Fatalf("close: %v", err)
	}
	x.blocks(1)
	a, _ = c.Origins(ctx, hall, root.Public, d1)
	if m = only(t, a, o); !m.Closed || m.HasDevice {
		t.Fatalf("closed: %+v", m)
	}
	if err := c.Commit(ctx, hall, o, priv(3), []principal.Entry{e1}); err == nil {
		t.Fatal("a commit on a closed chain")
	}
}

// TestPack: the canonical packing, sorted and split where a page fills.
func TestPack(t *testing.T) {
	var es []borgrec.IndexEntry
	for i := 0; i < 40; i++ {
		es = append(es, borgrec.IndexEntry{App: "app", Unit: fmt.Sprintf("unit-%03d-%s", 39-i, bytes.Repeat([]byte{'x'}, 100)),
			Key: priv(1).PubKey().Compressed(), Label: string(bytes.Repeat([]byte{'l'}, 100)), Added: uint64(i)})
	}
	pages, err := pack(es)
	if err != nil || len(pages) < 2 {
		t.Fatalf("%d pages: %v", len(pages), err)
	}
	n, last := 0, ""
	for _, p := range pages {
		if _, err := borgrec.PagePlain(p); err != nil {
			t.Fatal(err)
		}
		for _, e := range p {
			if e.Unit <= last {
				t.Fatal("not ascending")
			}
			last = e.Unit
			n++
		}
	}
	if n != 40 {
		t.Fatalf("%d entries packed", n)
	}
	// a page takes entries until the next would not fit
	if _, err := borgrec.PagePlain(append(append([]borgrec.IndexEntry(nil), pages[0]...), pages[1][0])); err == nil {
		t.Fatal("the first page had room for the next entry")
	}
}

// TestOriginsCountsHostsAlike: a host that withholds a chain is not
// counted as answering alike, and too few answering is an error.
func TestOriginsCountsHostsAlike(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	c := newChain(t, x)
	root := rootKey(t, 1)
	x.hosts[1].Close()
	if _, err := c.Origins(ctx, hall, root.Public, nil); !errors.Is(err, hostclient.ErrFewHosts) {
		t.Fatalf("one host down: %v", err)
	}
	y := newWorld(t, 3)
	c = newChain(t, y)
	y.hide = true // the hosts lag the mint
	o, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: priv(2).PubKey(), Device: priv(3).PubKey()})
	if err != nil {
		t.Fatal(err)
	}
	y.hide = false
	y.hosts[0].Sync()
	y.hosts[1].Sync()
	a, err := c.Origins(ctx, hall, root.Public, nil)
	if err != nil || a.Hosts != 2 {
		t.Fatalf("two of three alike: %+v %v", a, err)
	}
	only(t, a, o)
}

func testWallet(b byte) *wallet.ProtoWallet {
	w, _ := wallet.NewProtoWallet(wallet.ProtoWalletArgs{Type: wallet.ProtoWalletArgsTypePrivateKey, PrivateKey: priv(b)})
	return w
}

func ensure(t *testing.T, c principal.Chain, w *wallet.ProtoWallet, home string) *principal.Principal {
	t.Helper()
	p, err := principal.Ensure(context.Background(), principal.Options{Wallet: w, Originator: "test", Home: home, Chain: c})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestPrincipalFirstDeviceThenSecond: bcommon principal over the adapter:
// the first device mints, a second device of the same wallet (a restored
// wallet) finds the chain and is admitted.
func TestPrincipalFirstDeviceThenSecond(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	w := testWallet(7)
	a := ensure(t, newChain(t, x), w, t.TempDir())
	if err := a.Step(ctx); err != nil {
		t.Fatalf("first device: %v", err)
	}
	x.blocks(1)
	hallA, oa, ok := a.Organization()
	if !ok {
		t.Fatal("no organization after the first step")
	}
	b := ensure(t, newChain(t, x), w, t.TempDir())
	if err := b.Step(ctx); err != nil {
		t.Fatalf("second device: %v", err)
	}
	x.blocks(1)
	hallB, ob, ok := b.Organization()
	if !ok || ob != oa || hallB != hallA {
		t.Fatalf("second device on %s %s, want %s %s", hallB, ob, hallA, oa)
	}
	c := newChain(t, x)
	for _, p := range []*principal.Principal{a, b} {
		if _, ok, err := c.Position(ctx, hallA, oa, p.Device()); err != nil || !ok {
			t.Fatalf("device not a signer: %v", err)
		}
	}
	// the index: an entry recorded is committed at the next grid point
	if err := a.Record(principal.Entry{App: "bweb", Unit: "site/example.com", Key: a.Device().Compressed(), Label: "bweb/site/example.com", Added: 1}); err != nil {
		t.Fatal(err)
	}
	if err := a.Step(ctx); err != nil {
		t.Fatal(err)
	}
	x.mu.Lock()
	grid := (x.w.Tip/36 + 1) * 36
	x.mu.Unlock()
	for {
		x.mu.Lock()
		tip := x.w.Tip
		x.mu.Unlock()
		if tip >= grid+2 {
			break
		}
		x.blocks(1)
	}
	if err := a.Step(ctx); err != nil {
		t.Fatalf("commit step: %v", err)
	}
	if q, _ := a.Queued(); len(q) != 0 {
		t.Fatalf("still queued: %+v", q)
	}
	x.blocks(1)
	org, err := x.w.Reader().Read(ctx, hallA, [borgrec.OriginLen]byte(oa))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(org.Sets.State[borgrec.SetIndex]); n != 1 {
		t.Fatalf("%d pages on the chain", n)
	}
}

// lagging answers Origins with no chains for its first n calls: hosts
// that had not seen the other device's mint.
type lagging struct {
	*Chain
	n int
}

func (l *lagging) Origins(ctx context.Context, hall string, root, device *ec.PublicKey) (principal.Answer, error) {
	if l.n > 0 {
		l.n--
		return principal.Answer{Hosts: 2}, nil
	}
	return l.Chain.Origins(ctx, hall, root, device)
}

// TestPrincipalTwoDevicesMintAtOnce: two devices mint before either sees
// the other's chain; once the first-use chain is deep enough, the device
// on the lesser chain joins the better one and closes its own.
func TestPrincipalTwoDevicesMintAtOnce(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	w := testWallet(8)
	a := ensure(t, &lagging{Chain: newChain(t, x), n: 1}, w, t.TempDir())
	b := ensure(t, &lagging{Chain: newChain(t, x), n: 1}, w, t.TempDir())
	for _, p := range []*principal.Principal{a, b} {
		if err := p.Step(ctx); err != nil {
			t.Fatalf("mint: %v", err)
		}
	}
	hall, oa, _ := a.Organization()
	_, ob, _ := b.Organization()
	if oa == ob {
		t.Fatal("the devices did not mint apart")
	}
	x.blocks(principal.FirstUseDepth)
	for i := 0; i < 2; i++ {
		for _, p := range []*principal.Principal{a, b} {
			if err := p.Step(ctx); err != nil {
				t.Fatalf("settle: %v", err)
			}
			x.blocks(1)
		}
	}
	_, oa, _ = a.Organization()
	_, ob, _ = b.Organization()
	if oa != ob {
		t.Fatalf("still apart: %s %s", oa, ob)
	}
	c := newChain(t, x)
	root, err := contextkey.Derive(ctx, w, "test", mustLabel(t))
	if err != nil {
		t.Fatal(err)
	}
	ans, err := c.Origins(ctx, hall, root.Public, nil)
	if err != nil {
		t.Fatal(err)
	}
	open := 0
	for _, cd := range ans.Candidates {
		if !cd.Closed {
			open++
			if cd.Origin != oa || cd.Members != 2 {
				t.Fatalf("the open chain %+v", cd)
			}
		}
	}
	if open != 1 || len(ans.Candidates) != 2 {
		t.Fatalf("candidates %+v", ans.Candidates)
	}
}

func mustLabel(t *testing.T) string {
	t.Helper()
	l, err := contextkey.BorgPrincipal(principal.DefaultName)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// TestRebuildRootStepOnTwin: an Admit whose parent's twin is mined is
// rebuilt by the adapter, with the root key it holds, on the twin.
func TestRebuildRootStepOnTwin(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	c := newChain(t, x)
	root := rootKey(t, 1)
	o, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: priv(2).PubKey(), Device: priv(3).PubKey()})
	if err != nil {
		t.Fatal(err)
	}
	x.blocks(1)
	org, err := c.read(ctx, hall, o)
	if err != nil {
		t.Fatal(err)
	}
	first, anchor, err := c.tipAndAnchor(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	// a root step on the first token, as Admit builds it, not yet sent
	rk, _ := c.rootKeys(root)
	n := engine2.NextRoot(first, org.Walk.TipOrg, borgrec.Txid(first), borgrec.ByRoot)
	n.Name = org.Walk.TipOrg.Name
	if _, err := (engine2.Lists{}).Apply(n, org.Sets.State); err != nil {
		t.Fatal(err)
	}
	rs, err := c.e.RootStep(ctx, rk, rk, first, org.Walk.TipOrg, anchor, n)
	if err != nil {
		t.Fatal(err)
	}
	// its parent's twin: the same spend, its unlock encoded another way
	twin, _ := transaction.NewTransactionFromHex(first.Hex())
	bs := twin.Inputs[0].UnlockingScript.Bytes()
	twin.Inputs[0].UnlockingScript = script.NewFromBytes(append([]byte{0x4c}, bs...))
	rebuilt, srcs, err := c.rebuild(ctx, state2.Entry{}, rs, map[chainhash.Hash]*transaction.Transaction{*first.TxID(): twin})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if *rebuilt.Inputs[0].SourceTXID != *twin.TxID() || *rebuilt.Inputs[1].SourceTXID != *twin.TxID() || len(srcs) != 2 {
		t.Fatal("not rebuilt on the twin")
	}
	if _, _, err := borgrec.CheckRootTx(twin, twin, rebuilt); err != nil {
		t.Fatalf("rebuilt root step: %v", err)
	}
	// a root key this process never held: wait, not refuse
	d := newChain(t, x)
	if _, _, err := d.rebuild(ctx, state2.Entry{}, rs, nil); !errors.Is(err, errNoKey) || errors.Is(err, engine2.ErrRebuild) {
		t.Fatalf("no key: %v", err)
	}
}

// TestRebuildCommitStepOnTwin: a Commit's step whose parent's twin is
// mined is rebuilt by the device key the adapter holds; a device key it
// never held waits.
func TestRebuildCommitStepOnTwin(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	c := newChain(t, x)
	root := rootKey(t, 1)
	o, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: priv(2).PubKey(), Device: priv(3).PubKey()})
	if err != nil {
		t.Fatal(err)
	}
	x.blocks(1)
	org, err := c.read(ctx, hall, o)
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.tx(ctx, hall, org.Walk.Tip)
	if err != nil {
		t.Fatal(err)
	}
	e := principal.Entry{App: "bweb", Unit: "site/example.com", Key: priv(3).PubKey().Compressed(), Label: "Site", Added: 1}
	if err := c.Commit(ctx, hall, o, priv(3), []principal.Entry{e}); err != nil {
		t.Fatal(err)
	}
	x.blocks(1)
	org, err = c.read(ctx, hall, o)
	if err != nil {
		t.Fatal(err)
	}
	step, err := c.tx(ctx, hall, org.Walk.Tip)
	if err != nil || borgrec.Txid(step) == borgrec.Txid(first) {
		t.Fatalf("no step: %v", err)
	}
	twin, _ := transaction.NewTransactionFromHex(first.Hex())
	bs := twin.Inputs[0].UnlockingScript.Bytes()
	twin.Inputs[0].UnlockingScript = script.NewFromBytes(append([]byte{0x4c}, bs...))
	parents := map[chainhash.Hash]*transaction.Transaction{*first.TxID(): twin}
	rebuilt, srcs, err := c.rebuild(ctx, state2.Entry{}, step, parents)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if *rebuilt.Inputs[0].SourceTXID != *twin.TxID() || len(srcs) != 1 {
		t.Fatal("not rebuilt on the twin")
	}
	if _, err := borgrec.CheckStepTx(twin, rebuilt); err != nil {
		t.Fatalf("rebuilt step: %v", err)
	}
	if _, _, err := newChain(t, x).rebuild(ctx, state2.Entry{}, step, parents); !errors.Is(err, errNoKey) {
		t.Fatalf("no device key: %v", err)
	}
}

// TestWalletOnlyRoot: mint, admit and commit with a root key that is a
// wallet alone; the second device reads what the first committed, in the
// epoch the root opened through its wallet.
func TestWalletOnlyRoot(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	c := newChain(t, x)
	root := walletRoot(t, 1)
	o, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: priv(2).PubKey(), Device: priv(3).PubKey()})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	x.blocks(1)
	e := principal.Entry{App: "bweb", Unit: "site/example.com", Key: priv(3).PubKey().Compressed(), Label: "Site", Added: 1}
	if err := c.Commit(ctx, hall, o, priv(3), []principal.Entry{e}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	x.blocks(1)
	if err := c.Admit(ctx, hall, o, root, priv(4).PubKey()); err != nil {
		t.Fatalf("admit: %v", err)
	}
	x.blocks(1)
	if got, err := c.Index(ctx, hall, o, priv(4)); err != nil || len(got) != 1 {
		t.Fatalf("the admitted device reads %+v %v", got, err)
	}
}

// liar answers the origins class with an extra origin, and forwards the
// rest to an honest host.
func liar(t *testing.T, to string, extra [borgrec.OriginLen]byte) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, to+r.URL.Path, bytes.NewReader(body))
		req.Header = r.Header.Clone()
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer func() { _ = res.Body.Close() }()
		out, _ := io.ReadAll(res.Body)
		if bytes.Contains(body, []byte(`"origins"`)) {
			var a struct {
				Type   string `json:"type"`
				Result struct {
					Origins []string `json:"origins"`
				} `json:"result"`
			}
			_ = json.Unmarshal(out, &a)
			a.Result.Origins = append(a.Result.Origins, hex.EncodeToString(extra[:]))
			out, _ = json.Marshal(a)
		}
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(out)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestOriginsRefusesOtherRoot: a host names a real chain under another
// root; it is left out with a note, and the others still answer.
func TestOriginsRefusesOtherRoot(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	c := newChain(t, x)
	mine, other := rootKey(t, 1), rootKey(t, 6)
	om, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: mine, Recovery: priv(2).PubKey(), Device: priv(3).PubKey()})
	if err != nil {
		t.Fatal(err)
	}
	oo, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: other, Recovery: priv(2).PubKey(), Device: priv(7).PubKey()})
	if err != nil {
		t.Fatal(err)
	}
	x.blocks(1)
	var notes []engine2.Notice
	var mu sync.Mutex
	d, err := New(Options{Journal: filepath.Join(t.TempDir(), "j.jsonl"), Funder: &coins{k: priv(9)}, Fees: fees, Net: x,
		Hosts:   []*hostclient.Client{{Base: x.hosts[0].URL}, {Base: liar(t, x.hosts[1].URL, [borgrec.OriginLen]byte(oo))}},
		Headers: x.w.Headers(), Spends: x.w.Spends(),
		Notify: func(n engine2.Notice) { mu.Lock(); notes = append(notes, n); mu.Unlock() }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Shut() })
	a, err := d.Origins(ctx, hall, mine.Public, nil)
	if err != nil {
		t.Fatalf("origins: %v", err)
	}
	if len(a.Candidates) != 1 || a.Candidates[0].Origin != om {
		t.Fatalf("candidates %+v", a.Candidates)
	}
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, n := range notes {
		found = found || (n.What == "origin" && errors.Is(n.Err, ErrOtherRoot) && n.Txid == hex.EncodeToString(oo[:]))
	}
	if !found {
		t.Fatalf("no note of the other root's chain: %+v", notes)
	}
}

// TestCommitDuplicateAndLostRace: an entry named twice is refused; a step
// another device's step beat to the tip is ErrLostRace, not nil.
func TestCommitDuplicateAndLostRace(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	c := newChain(t, x)
	root := rootKey(t, 1)
	o, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: priv(2).PubKey(), Device: priv(3).PubKey()})
	if err != nil {
		t.Fatal(err)
	}
	x.blocks(1)
	if err := c.Admit(ctx, hall, o, root, priv(4).PubKey()); err != nil {
		t.Fatal(err)
	}
	x.blocks(1)
	e := principal.Entry{App: "bweb", Unit: "site/example.com", Key: priv(3).PubKey().Compressed(), Label: "Site", Added: 1}
	if err := c.Commit(ctx, hall, o, priv(3), []principal.Entry{e, e}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("a duplicate: %v", err)
	}
	// the second device's view is a block behind: it builds on the tip the
	// first device's step spends
	org, err := c.read(ctx, hall, o)
	if err != nil {
		t.Fatal(err)
	}
	old := borgrec.Outpoint(org.Walk.Tip, borgrec.VoutToken)
	if err := c.Commit(ctx, hall, o, priv(3), []principal.Entry{e}); err != nil {
		t.Fatalf("the first commit: %v", err)
	}
	d, err := New(Options{Journal: filepath.Join(t.TempDir(), "j.jsonl"), Funder: &coins{k: priv(9)}, Fees: fees, Net: x,
		Hosts: x.clients(), Headers: x.w.Headers(), Spends: stale{x.w.Spends(), old}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Shut() })
	e2 := principal.Entry{App: "bdns", Unit: "zone/example.com", Key: priv(4).PubKey().Compressed(), Label: "Zone", Added: 2}
	if err := d.Commit(ctx, hall, o, priv(4), []principal.Entry{e2}); !errors.Is(err, ErrLostRace) {
		t.Fatalf("the lost commit: %v", err)
	}
}

// stale is a spends view that has not seen the spend of one outpoint: it
// answers for it what it answers for an outpoint nothing spends.
type stale struct {
	reader.Spends
	hide [borgrec.OriginLen]byte
}

func (s stale) Spend(ctx context.Context, o [borgrec.OriginLen]byte) (reader.Spend, error) {
	if o == s.hide {
		return s.Spends.Spend(ctx, [borgrec.OriginLen]byte{0xee})
	}
	return s.Spends.Spend(ctx, o)
}

// TestAdmitFromAnotherHome: an Admit by a home whose journal did not
// build the index group's gseq 0 record takes the predecessor carrier
// from the hosts, unproven though they answer it mined, so the group
// record past gseq 0 is admitted.
func TestAdmitFromAnotherHome(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	root, rec, d1, d2 := rootKey(t, 1), priv(2).PubKey(), priv(3).PubKey(), priv(4).PubKey()
	o, err := newChain(t, x).Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: rec, Device: d1})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	x.blocks(1)
	c2 := newChain(t, x)
	// the hosts answer the predecessor as mined, with a path: it must
	// still go unproven
	ask := c2.e.Carrier
	c2.e.Carrier = func(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, id [32]byte) (*transaction.Transaction, error) {
		tx, err := ask(ctx, hall, origin, id)
		if tx != nil {
			h := chainhash.Hash(id)
			yes := true
			tx.MerklePath = transaction.NewMerklePath(1, [][]*transaction.PathElement{{{Offset: 0, Hash: &h, Txid: &yes}}})
		}
		return tx, err
	}
	if err := c2.Admit(ctx, hall, o, root, d2); err != nil {
		t.Fatalf("admit from another home: %v", err)
	}
	x.blocks(1)
	org, err := x.w.Reader().Read(ctx, hall, [borgrec.OriginLen]byte(o))
	if err != nil {
		t.Fatal(err)
	}
	if _, st, err := indexGroup(ctx, org); err != nil || !st.Holds(d2.Compressed()) || st.Tip.Seq != 1 {
		t.Fatalf("index group: %+v %v", st, err)
	}
}

// TestTokensWaitForTheirBlock: with blocks held, Mint, Admit and Commit
// each send a token the hosts do not take before its block. Each counts
// it as sent (no error, so a caller does not build a conflicting token
// again), Resend answers ErrWaiting until the block, and the hosts hold
// each token once it is mined.
func TestTokensWaitForTheirBlock(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	x.hold = true
	c := newChain(t, x)
	root, d1, d2 := rootKey(t, 1), priv(3).PubKey(), priv(4).PubKey()
	settle := func(what string) {
		t.Helper()
		if err := c.Resend(ctx); !errors.Is(err, ErrWaiting) {
			t.Fatalf("%s: resend before the block: %v, want ErrWaiting", what, err)
		}
		x.mine()
		if err := c.Resend(ctx); err != nil {
			t.Fatalf("%s: resend after the block: %v", what, err)
		}
		for _, e := range c.Journal().List(nil) {
			if e.Status == state2.Void {
				t.Fatalf("%s: %s %s void", what, e.Kind, e.Txid)
			}
		}
	}
	o, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: priv(2).PubKey(), Device: d1})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	settle("mint")
	if m := only(t, must(c.Origins(ctx, hall, root.Public, d1)), o); m.Tokens != 1 || !m.HasDevice {
		t.Fatalf("minted: %+v", m)
	}
	if err := c.Admit(ctx, hall, o, root, d2); err != nil {
		t.Fatalf("admit: %v", err)
	}
	settle("admit")
	if m := only(t, must(c.Origins(ctx, hall, root.Public, d2)), o); m.Tokens != 2 || m.Members != 2 {
		t.Fatalf("admitted: %+v", m)
	}
	e := principal.Entry{App: "bweb", Unit: "site-a", Key: d1.Compressed(), Label: "Site A", Added: 1}
	if err := c.Commit(ctx, hall, o, priv(3), []principal.Entry{e}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	settle("commit")
	if got, err := c.Index(ctx, hall, o, priv(4)); err != nil || len(got) != 1 {
		t.Fatalf("index %+v %v", got, err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestMintOnUnseenFeeCoin (D11): the fee coins are not yet at the node, so
// the chain tree and the seq 0 token are "missing inputs". Mint returns
// the origin (both journaled), a second Mint returns the same origin and
// pays for nothing, and Resend sends both once the coins are there.
func TestMintOnUnseenFeeCoin(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	x.late = true
	f := &coins{k: priv(9), x: x}
	c, err := New(Options{Journal: filepath.Join(t.TempDir(), "spine.jsonl"), Funder: f, Fees: fees, Net: x,
		Hosts: x.clients(), Headers: x.w.Headers(), Spends: x.w.Spends()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Shut() })
	root, d1 := rootKey(t, 1), priv(3).PubKey()
	m := principal.Mint{Hall: hall, Root: root, Recovery: priv(2).PubKey(), Device: d1}
	o, err := c.Mint(ctx, m)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if len(c.Waiting()) != 1 {
		t.Fatalf("waiting %+v, want the seq 0 token", c.Waiting())
	}
	paid := f.n
	again, err := c.Mint(ctx, m)
	if err != nil || again != o {
		t.Fatalf("mint again: %s %v, want %s", again, err, o)
	}
	if f.n != paid {
		t.Fatalf("mint again paid %d more coins", f.n-paid)
	}
	if err := c.Resend(ctx); !errors.Is(err, engine2.ErrUnsent) {
		t.Fatalf("resend before the coins: %v, want ErrUnsent", err)
	}
	x.see()
	if err := c.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if w := c.Waiting(); len(w) != 0 {
		t.Fatalf("still waiting: %+v", w)
	}
	if m := only(t, must(c.Origins(ctx, hall, root.Public, d1)), o); m.Tokens != 1 || !m.HasDevice {
		t.Fatalf("minted: %+v", m)
	}
}

// TestNothingBuiltOnAWaitingToken: while the root's admit token waits for
// its block the hosts still read the tip before it, so another Admit, a
// Close or a Commit would spend the same tip. Each answers ErrWaiting and
// builds nothing; after the block they act.
func TestNothingBuiltOnAWaitingToken(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	c := newChain(t, x)
	root, d1, d2, d3 := rootKey(t, 1), priv(3).PubKey(), priv(4).PubKey(), priv(5).PubKey()
	o, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: priv(2).PubKey(), Device: d1})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	x.hold = true
	if err := c.Admit(ctx, hall, o, root, d2); err != nil {
		t.Fatalf("admit: %v", err)
	}
	tokens := len(c.Journal().List(func(e state2.Entry) bool { return e.Kind == state2.KindToken }))
	e := principal.Entry{App: "bweb", Unit: "site-a", Key: d1.Compressed(), Label: "Site A", Added: 1}
	for what, err := range map[string]error{
		"admit":  c.Admit(ctx, hall, o, root, d3),
		"close":  c.Close(ctx, hall, o, root),
		"commit": c.Commit(ctx, hall, o, priv(3), []principal.Entry{e}),
	} {
		if !errors.Is(err, ErrWaiting) {
			t.Fatalf("%s on a waiting token: %v, want ErrWaiting", what, err)
		}
	}
	if n := len(c.Journal().List(func(e state2.Entry) bool { return e.Kind == state2.KindToken })); n != tokens {
		t.Fatalf("%d tokens journaled, want %d", n, tokens)
	}
	x.mine()
	if err := c.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if err := c.Admit(ctx, hall, o, root, d3); err != nil {
		t.Fatalf("admit after the block: %v", err)
	}
}

func chainOn(t *testing.T, x *world, f *coins) *Chain {
	t.Helper()
	c, err := New(Options{Journal: filepath.Join(t.TempDir(), "spine.jsonl"), Funder: f, Fees: fees, Net: x,
		Hosts: x.clients(), Headers: x.w.Headers(), Spends: x.w.Spends()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Shut() })
	return c
}

// TestMintAfterUnsentVoided: fee coins that never reach the node. The
// mint's tree is "missing inputs" every time; once no node has taken it
// for RebroadcastAfter blocks it is void, the seq 0 token on it too, and
// Mint, no longer finding that mint waiting, builds a fresh one.
func TestMintAfterUnsentVoided(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	x.late = true
	c := chainOn(t, x, &coins{k: priv(9), x: x})
	m := principal.Mint{Hall: hall, Root: rootKey(t, 1), Recovery: priv(2).PubKey(), Device: priv(3).PubKey()}
	o, err := c.Mint(ctx, m)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	_ = c.Resend(ctx) // the clock starts
	x.blocks(6)
	_ = c.Resend(ctx)
	if w := c.Waiting(); len(w) != 0 {
		t.Fatalf("after 6 blocks with no node taking the mint: waiting %+v", w)
	}
	x.see()
	again, err := c.Mint(ctx, m)
	if err != nil {
		t.Fatalf("mint again: %v", err)
	}
	if again == o {
		t.Fatal("mint again returned the voided mint")
	}
	if err := c.Resend(ctx); err != nil {
		t.Fatalf("resend: %v", err)
	}
	only(t, must(c.Origins(ctx, hall, m.Root.Public, m.Device)), again)
}

// TestMintReusesSpareTree: a Mint that fails after its chain tree (the
// funder fails the next fee) leaves the tree journaled with no token on
// it; the next Mint uses that tree rather than build and pay for another.
func TestMintReusesSpareTree(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	f := &coins{k: priv(9), fail: errors.New("wallet locked"), failAt: 2}
	c := chainOn(t, x, f)
	m := principal.Mint{Hall: hall, Root: rootKey(t, 1), Recovery: priv(2).PubKey(), Device: priv(3).PubKey()}
	if _, err := c.Mint(ctx, m); err == nil {
		t.Fatal("mint with a failing funder succeeded")
	}
	f.mu.Lock()
	f.fail = nil
	f.mu.Unlock()
	o, err := c.Mint(ctx, m)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	rk, _ := c.rootKeys(m.Root)
	trees := c.Journal().Trees("chain:" + hex.EncodeToString(rk.Pub()))
	if len(trees) != 1 {
		t.Fatalf("%d chain trees journaled, want 1", len(trees))
	}
	if o != principal.Origin(borgrec.Outpoint([32]byte(must(chainhash.NewHashFromHex(trees[0].Txid))[:]), 0)) {
		t.Fatal("the origin is not the first tree's")
	}
}

// TestHoldBeforeResend: a process that resends before it acts holds its
// keys first (Hold): a step whose parent's twin was adopted is rebuilt by
// the device key held, where a process that never held it waits. Commit
// holds its device key before it answers ErrWaiting.
func TestHoldBeforeResend(t *testing.T) {
	ctx := context.Background()
	x := newWorld(t, 2)
	c := newChain(t, x)
	root := rootKey(t, 1)
	o, err := c.Mint(ctx, principal.Mint{Hall: hall, Root: root, Recovery: priv(2).PubKey(), Device: priv(3).PubKey()})
	if err != nil {
		t.Fatal(err)
	}
	x.blocks(1)
	org := must(c.read(ctx, hall, o))
	first := must(c.tx(ctx, hall, org.Walk.Tip))
	e := principal.Entry{App: "bweb", Unit: "site/example.com", Key: priv(3).PubKey().Compressed(), Label: "Site", Added: 1}
	if err := c.Commit(ctx, hall, o, priv(3), []principal.Entry{e}); err != nil {
		t.Fatal(err)
	}
	x.blocks(1)
	step := must(c.tx(ctx, hall, must(c.read(ctx, hall, o)).Walk.Tip))
	twin, _ := transaction.NewTransactionFromHex(first.Hex())
	bs := twin.Inputs[0].UnlockingScript.Bytes()
	twin.Inputs[0].UnlockingScript = script.NewFromBytes(append([]byte{0x4c}, bs...))
	parents := map[chainhash.Hash]*transaction.Transaction{*first.TxID(): twin}

	d := newChain(t, x)
	if _, _, err := d.rebuild(ctx, state2.Entry{}, step, parents); !errors.Is(err, errNoKey) {
		t.Fatalf("before Hold: %v, want errNoKey", err)
	}
	if err := d.Hold(root, priv(3)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.rebuild(ctx, state2.Entry{}, step, parents); err != nil {
		t.Fatalf("after Hold: %v", err)
	}

	// Commit on a waiting token holds the device key all the same
	x.hold = true
	if err := c.Admit(ctx, hall, o, root, priv(4).PubKey()); err != nil {
		t.Fatal(err)
	}
	if err := c.Commit(ctx, hall, o, priv(5), []principal.Entry{e}); !errors.Is(err, ErrWaiting) {
		t.Fatalf("commit on a waiting token: %v", err)
	}
	c.mu.Lock()
	held := c.keys[hex.EncodeToString(priv(5).PubKey().Compressed())] != nil
	c.mu.Unlock()
	if !held {
		t.Fatal("Commit answered ErrWaiting without holding its device key")
	}
}
