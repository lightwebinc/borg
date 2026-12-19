package e2e

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/template/p2pkh"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/testchain"
	"github.com/lightwebinc/bcommon/wirewallet"
	"github.com/lightwebinc/overlay-engine/pkg/hosttest"

	"github.com/lightwebinc/borg/borgrec"
)

// chainWallet is a BRC-100 wallet on the devchain: the SDK's proto wallet
// for keys and signatures, and a createAction that pays its outputs from
// the coinbase coins it was given, keeps its change, and broadcasts.
type chainWallet struct {
	*wallet.CompletedProtoWallet
	mu    sync.Mutex
	k     *ec.PrivateKey
	c     *testchain.Chain
	coins []coin
}

// coin is an output that pays the wallet.
type coin struct {
	tx   *transaction.Transaction
	vout uint32
}

func (w *chainWallet) lock() *script.Script {
	a, _ := script.NewAddressFromPublicKey(w.k.PubKey(), true)
	l, _ := p2pkh.Lock(a)
	return l
}

func (w *chainWallet) CreateAction(_ context.Context, a wallet.CreateActionArgs, _ string) (*wallet.CreateActionResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.coins) == 0 {
		return nil, fmt.Errorf("the wallet has no coin")
	}
	cn := w.coins[0]
	w.coins = w.coins[1:]
	src := cn.tx
	if mp, h, ok := w.c.Proof(src.TxID().String()); ok {
		src.MerklePath, _ = mp, h
	}
	tx := transaction.NewTransaction()
	un, _ := p2pkh.Unlock(w.k, nil)
	tx.AddInput(&transaction.TransactionInput{SourceTXID: src.TxID(), SourceTxOutIndex: cn.vout, SourceTransaction: src,
		SequenceNumber: transaction.MaxTxInSequenceNum, UnlockingScriptTemplate: un})
	var out uint64
	for _, o := range a.Outputs {
		s := script.Script(o.LockingScript)
		tx.AddOutput(&transaction.TransactionOutput{Satoshis: o.Satoshis, LockingScript: &s})
		out += o.Satoshis
	}
	// change at the end, a flat fee
	in := src.Outputs[cn.vout].Satoshis
	if in < out+1000 {
		return nil, fmt.Errorf("the coin is too small")
	}
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: in - out - 1000, LockingScript: w.lock()})
	if err := tx.Sign(); err != nil {
		return nil, err
	}
	if err := w.c.Send(tx); err != nil {
		return nil, err
	}
	w.coins = append(w.coins, coin{tx, uint32(len(tx.Outputs) - 1)}) //nolint:gosec // few outputs
	beef, err := tx.AtomicBEEF(false)
	if err != nil {
		return nil, err
	}
	return &wallet.CreateActionResult{Txid: *tx.TxID(), Tx: beef}, nil
}

// TestCommandOnDevchain builds the borg command and runs it against the
// devchain (bcommon testchain over HTTP, as cmd/devchain serves it: the
// node RPC, the asset API and the native header source), two version 2
// hosts in the overlay-engine host, and a BRC-100 wallet over the wallet
// wire: an organization made, a group, a member added as bsecret's enroll
// approve adds one, and every step read back by the command's reader.
func TestCommandOnDevchain(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the command")
	}
	chain := testchain.New(100)
	cs := httptest.NewServer(chain)
	t.Cleanup(cs.Close)

	newWallet := func(b byte) (*chainWallet, string) {
		k, _ := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{b}, 32))
		pw, err := wallet.NewCompletedProtoWallet(k)
		if err != nil {
			t.Fatal(err)
		}
		w := &chainWallet{CompletedProtoWallet: pw, k: k, c: chain}
		addr, _ := script.NewAddressFromPublicKey(k.PubKey(), true)
		have := map[string]bool{}
		for _, id := range chain.Txids() {
			have[id] = true
		}
		if _, err := chain.Generate(4, addr.AddressString); err != nil {
			t.Fatal(err)
		}
		for _, id := range chain.Txids() {
			if tx := chain.Tx(id); !have[id] && tx != nil && len(tx.Inputs) == 1 && tx.Inputs[0].SourceTxOutIndex == 0xffffffff {
				w.coins = append(w.coins, coin{tx, 0})
			}
		}
		ws := httptest.NewServer(wirewallet.Serve(w))
		t.Cleanup(ws.Close)
		return w, ws.URL
	}
	_, wallet1 := newWallet(0x41)
	_, wallet2 := newWallet(0x42)
	_, wallet3 := newWallet(0x43)
	if _, err := chain.Generate(testchain.Maturity, "1BitcoinEaterAddressDontSendf59kuE"); err != nil {
		t.Fatal(err)
	}

	const hall = "acme_qwertyuiop"
	var hosts []string
	for i := 0; i < 2; i++ {
		h := hosttest.New(t, hosttest.Options{
			Modules: []string{name},
			Settings: map[string]string{
				"OVERLAY_TOPICS":            borgrec.Topic(hall),
				"OVERLAY_CHAIN_TRACKER_URL": cs.URL,
				"BORG_HALLS":                hall,
				"BORG_STATE_DIR":            t.TempDir(),
			},
		})
		hosts = append(hosts, h.URL())
	}

	bin := filepath.Join(t.TempDir(), "borg")
	b := exec.Command("go", "build", "-o", bin, "./cmd/borg")
	b.Dir = ".."
	b.Env = append(os.Environ(), "GOWORK=off")
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home := filepath.Join(t.TempDir(), "home")
	runOn := func(home string, args ...string) string {
		t.Helper()
		c := exec.Command(bin, append([]string{"-home", home}, args...)...)
		c.Env = []string{"HOME=" + t.TempDir()}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("borg %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run := func(args ...string) string { t.Helper(); return runOn(home, args...) }
	runWant := func(code int, args ...string) string {
		t.Helper()
		c := exec.Command(bin, append([]string{"-home", home}, args...)...)
		c.Env = []string{"HOME=" + t.TempDir()}
		out, err := c.CombinedOutput()
		if c.ProcessState.ExitCode() != code {
			t.Fatalf("borg %v: %v, want exit %d\n%s", args, err, code, out)
		}
		if strings.Contains(string(out), "refused") {
			t.Fatalf("borg %v: a host refused\n%s", args, out)
		}
		return string(out)
	}
	run("-hall", hall, "-wallet", wallet1, "-hosts", strings.Join(hosts, ","), "-chain", "asset:"+cs.URL,
		"-header-url", cs.URL, "-settle", "rpc:"+cs.URL+"/rpc", "-devchain", "init")
	run("org", "create", "acme", "-recovery", key(2))
	member := key(3)
	run("group", "create", "vault")
	run("org", "add", member, "-group", "vault")
	out := run("org", "show")
	for _, want := range []string{"name     acme", "roll     1 grants", "vault epoch 1, 2 members", "status   live"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show: want %q in\n%s", want, out)
		}
	}
	// D3 and D8 on real hosts: a device paired into the group, the root
	// handed to a second wallet, every group rotated by it.
	run("device", "pair", key(5), "-group", "vault")
	// the handover, its block held: the home keeps its wallet until the
	// token mines, so a token the network dropped cannot leave it on a
	// key that holds nothing; confirm takes the new wallet after the block
	chain.SetHold(true)
	if out := runWant(3, "org", "handover", "-to-wallet", wallet2); !strings.Contains(out, "wallet   "+wallet2+" once the token mines") {
		t.Fatalf("handover before its block:\n%s", out)
	}
	homeWallet := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(home, "borg.json"))
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`"wallet": *"([^"]*)"`).FindSubmatch(b)
		if m == nil {
			t.Fatalf("settings:\n%s", b)
		}
		return string(m[1])
	}
	if w := homeWallet(); w != wallet1 {
		t.Fatalf("the home took %s before the handover mined", w)
	}
	runWant(3, "confirm")
	if w := homeWallet(); w != wallet1 {
		t.Fatalf("the home took %s before the handover mined", w)
	}
	chain.Mine()
	if out := runWant(0, "confirm"); !strings.Contains(out, "wallet   "+wallet2) {
		t.Fatalf("confirm after the handover mined:\n%s", out)
	}
	chain.SetHold(false)
	if w := homeWallet(); w != wallet2 {
		t.Fatalf("the home is on %s after the handover mined", w)
	}
	if out := run("org", "show"); !strings.Contains(out, "ALERT    rotation due") {
		t.Fatalf("after handover:\n%s", out)
	}
	run("group", "rotate", "-all")
	out = run("org", "show")
	for _, want := range []string{"vault epoch 3, 3 members", "signer   " + key(5)} {
		if !strings.Contains(out, want) {
			t.Fatalf("after rotate: want %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "ALERT") {
		t.Fatalf("after rotate:\n%s", out)
	}
	run("confirm")

	// D9 kind 1 on real hosts, the blocks held as on the lab: a role
	// defined, then bound to the group. Each root step waits for its block
	// before it goes to the hosts, which admit a token only with its own
	// proof; sent unproven, both refused it as beef (the lab's D9).
	chain.SetHold(true)
	for _, args := range [][]string{
		{"role", "define", "reader", "-permission", "bsecret/release/*"},
		{"bind", "reader", "-to", "vault", "-expiry", "720h"},
	} {
		if out := runWant(3, args...); !strings.Contains(out, "once it mines") {
			t.Fatalf("borg %v before its block:\n%s", args, out)
		}
		runWant(3, "confirm")
		chain.Mine()
		runWant(0, "confirm")
	}
	chain.SetHold(false)
	if out := run("policy", "list"); !strings.Contains(out, "kind 0 role reader") || !strings.Contains(out, "kind 1 role reader") {
		t.Fatalf("policy list:\n%s", out)
	}

	// D5 on real hosts: a device paired by its own wallet halts the chain
	// from its own home; the root resumes past the halt, dropping it.
	run("device", "pair", "-device-wallet", wallet3)
	dev := filepath.Join(t.TempDir(), "device")
	runOn(dev, "-hall", hall, "-wallet", wallet3, "-hosts", strings.Join(hosts, ","), "-chain", "asset:"+cs.URL,
		"-header-url", cs.URL, "-settle", "rpc:"+cs.URL+"/rpc", "-devchain", "init")
	var origin, tip string
	for _, l := range strings.Split(run("org", "show"), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "origin" {
			origin = f[1]
		} else if len(f) > 1 && f[0] == "tip" {
			tip = f[1]
		}
	}
	used := runOn(dev, "org", "use", origin)
	m := regexp.MustCompile(`key ([0-9a-f]{66})`).FindStringSubmatch(used)
	if m == nil {
		t.Fatalf("org use:\n%s", used)
	}
	runOn(dev, "org", "halt", "-confirm", "HALT")
	run("confirm")
	if out := run("org", "show"); !strings.Contains(out, "status   halted") || !strings.Contains(out, "ALERT    halted") {
		t.Fatalf("after the halt:\n%s", out)
	}
	run("org", "resume", "-base", tip, "-drop-signer", m[1])
	run("confirm")
	out = run("org", "show")
	if !strings.Contains(out, "status   live") || strings.Contains(out, "signer   "+m[1]) || strings.Contains(out, "ALERT") {
		t.Fatalf("after the resume:\n%s", out)
	}
}

func key(b byte) string {
	k, _ := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{0x30 + b}, 32))
	return fmt.Sprintf("%x", k.PubKey().Compressed())
}
