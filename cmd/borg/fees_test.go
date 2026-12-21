package main

import (
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/template/p2pkh"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/bcommon/nodeapi"

	"github.com/lightwebinc/borg/internal/state2"
)

// Proof is the world's proof of a mined transaction, as readertest mines
// it: alone in its block.
func (x *world) Proof(_ context.Context, id chainhash.Hash) (*transaction.MerklePath, uint32, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if _, ok := x.txs[[32]byte(id)]; !ok {
		return nil, 0, nodeapi.ErrNotMined
	}
	h := x.w.Height([32]byte(id))
	yes := true
	return transaction.NewMerklePath(h, [][]*transaction.PathElement{{{Offset: 0, Hash: &id, Txid: &yes}}}), h, nil
}

// took are the satoshis each payment the test wallets internalized paid.
var (
	tookMu sync.Mutex
	took   = map[*payWallet][]uint64{}
)

// InternalizeAction takes a BRC-29 payment that pays this wallet's key.
func (w *payWallet) InternalizeAction(ctx context.Context, args wallet.InternalizeActionArgs, _ string) (*wallet.InternalizeActionResult, error) {
	tx, err := transaction.NewTransactionFromBEEF(args.Tx)
	if err != nil || len(args.Outputs) != 1 || args.Outputs[0].PaymentRemittance == nil {
		return nil, errors.New("pay wallet: one BRC-29 output in a BEEF")
	}
	for _, in := range tx.Inputs {
		if in.SourceTransaction == nil || in.SourceTransaction.MerklePath == nil {
			return nil, errors.New("pay wallet: a parent without its proof")
		}
	}
	o, r := args.Outputs[0], args.Outputs[0].PaymentRemittance
	yes := true
	pub, err := w.GetPublicKey(ctx, wallet.GetPublicKeyArgs{EncryptionArgs: wallet.EncryptionArgs{ProtocolID: bwallet.PaymentProtocol,
		KeyID:        bwallet.PaymentKeyID(base64.StdEncoding.EncodeToString(r.DerivationPrefix), base64.StdEncoding.EncodeToString(r.DerivationSuffix)),
		Counterparty: wallet.Counterparty{Type: wallet.CounterpartyTypeOther, Counterparty: r.SenderIdentityKey}}, ForSelf: &yes}, "")
	if err != nil {
		return nil, err
	}
	a, _ := script.NewAddressFromPublicKey(pub.PublicKey, true)
	want, _ := p2pkh.Lock(a)
	if int(o.OutputIndex) >= len(tx.Outputs) || !tx.Outputs[o.OutputIndex].LockingScript.Equals(want) {
		return nil, errors.New("pay wallet: the output does not pay this wallet's key")
	}
	tookMu.Lock()
	took[w] = append(took[w], tx.Outputs[o.OutputIndex].Satoshis)
	tookMu.Unlock()
	return &wallet.InternalizeActionResult{Accepted: true}, nil
}

func tookBy(w *payWallet) []uint64 {
	tookMu.Lock()
	defer tookMu.Unlock()
	return append([]uint64(nil), took[w]...)
}

// R197: fees return pays every mined, unspent fee coin back to the wallet
// in one BRC-29 payment, journaled; after it the next fee is a new wallet
// payment.
func TestFeesReturn(t *testing.T) {
	r, w := walletRig(t)
	r.must("-hall", testHall, "init")
	r.must("org", "create", "acme")
	r.must("group", "create", "team")
	r.want(exitUsage, "flags only", "fees", "return", "x")
	r.want(exitUsage, "no -yes", "fees", "return", "-redeliver", "ab", "-yes")
	pays := w.pays.Load()
	r.want(exitOK, "would pay", "fees", "return")
	// a return the journal did not take spends nothing and leaves no notice
	sendReturn = func(context.Context, *env, *transaction.Transaction) error { return errors.New("disk full") }
	c0, o0, e0 := r.run("fees", "return", "-yes")
	sendReturn = func(ctx context.Context, e *env, tx *transaction.Transaction) error { return e.e.Return(ctx, tx) }
	if c0 != exitUsage || !strings.Contains(e0, "was not journaled") || len(tookBy(w)) != 0 {
		t.Fatalf("a failed journal: exit %d\n%s%s", c0, o0, e0)
	}
	if left, _ := filepath.Glob(filepath.Join(r.home, returnsDir, "*.json")); len(left) != 0 {
		t.Fatalf("notices left: %v", left)
	}
	if len(tookBy(w)) != 0 {
		t.Fatal("a preview paid")
	}
	c, o, e := r.run("fees", "return", "-yes")
	m := regexp.MustCompile(`(?m)^([0-9a-f]{64}): (\d+) satoshis paid back`).FindStringSubmatch(o)
	if c != exitOK || m == nil || len(tookBy(w)) != 1 {
		t.Fatalf("fees return: exit %d\n%s%s", c, o, e)
	}
	j, err := state2.Open(filepath.Join(r.home, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	ent, _, ok := j.Get(m[1])
	_ = j.Close()
	if !ok || ent.Kind != state2.KindReturn {
		t.Fatalf("the return is not journaled: %+v", ent)
	}
	r.want(exitRefused, "no mined, unspent fee coin", "fees", "return", "-yes")
	r.want(exitOK, "the wallet took fee return "+m[1], "fees", "return", "-redeliver", m[1])
	r.want(exitRefused, "not journaled", "fees", "return", "-redeliver", strings.Repeat("ab", 32))
	// a void return is never handed over
	j, err = state2.Open(filepath.Join(r.home, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := j.MarkVoid(m[1], "test", 1); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	r.want(exitRefused, "void", "fees", "return", "-redeliver", m[1])
	// the next change asks the wallet for a new coin
	r.must("group", "create", "next")
	if w.pays.Load() != pays+1 {
		t.Fatalf("after a return the wallet paid %d coin(s), want 1", w.pays.Load()-pays)
	}
}

// R197: change the network took and has not mined is a fee input, within
// UnminedDepth; past it, or below a built or void entry, or a carrier's,
// the wallet pays a new coin. UnminedDepth below zero spends mined change
// only.
func TestFunderSpendsUnminedChange(t *testing.T) {
	ctx := context.Background()
	pw, err := wallet.NewCompletedProtoWallet(priv(1))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		depth  int
		status string
		kind   string
		pays   int32 // payments over 6 fees
	}{
		{"broadcast within the cap", 3, state2.Broadcast, state2.KindTree, 2},
		{"sent within the cap", 3, state2.Sent, state2.KindToken, 2},
		{"default cap", 0, state2.Broadcast, state2.KindTree, 1},
		{"mined only", -1, state2.Broadcast, state2.KindTree, 6},
		{"built", 3, state2.Built, state2.KindTree, 6},
		{"carrier", 3, state2.Broadcast, state2.KindCarrier, 6},
	} {
		w := &payWallet{CompletedProtoWallet: pw}
		dir := t.TempDir()
		j, err := state2.Open(filepath.Join(dir, journalFile))
		if err != nil {
			t.Fatal(err)
		}
		f := &WalletFunder{W: w, Originator: "test", Amount: 2000, Journal: j, UnminedDepth: c.depth}
		for i := 0; i < 6; i++ {
			in, lock, err := f.Fee(ctx)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			tx := transaction.NewTransaction()
			tx.AddInput(&transaction.TransactionInput{SourceTXID: in.Tx.TxID(), SourceTxOutIndex: in.Vout, SequenceNumber: 0xffffffff})
			tx.AddOutput(&transaction.TransactionOutput{Satoshis: in.Tx.Outputs[in.Vout].Satoshis - 10, LockingScript: lock})
			if err := j.Add(state2.Entry{Kind: c.kind}, tx); err != nil {
				t.Fatal(err)
			}
			if c.status != state2.Built {
				if err := j.Mark(tx.TxID().String(), c.status, 0); err != nil {
					t.Fatal(err)
				}
			}
		}
		_ = j.Close()
		if got := w.pays.Load(); got != c.pays {
			t.Fatalf("%s: the wallet paid %d coin(s) over 6 fees, want %d", c.name, got, c.pays)
		}
	}
}

// A void ancestor keeps its descendants' change out.
func TestFunderDepthVoid(t *testing.T) {
	pw, err := wallet.NewCompletedProtoWallet(priv(1))
	if err != nil {
		t.Fatal(err)
	}
	j, err := state2.Open(filepath.Join(t.TempDir(), journalFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	f := &WalletFunder{W: &payWallet{CompletedProtoWallet: pw}, Journal: j}
	var prev *chainhash.Hash
	var ids []string
	for i := 0; i < 3; i++ {
		tx := transaction.NewTransaction()
		src := prev
		if src == nil {
			src = &chainhash.Hash{7}
		}
		tx.AddInput(&transaction.TransactionInput{SourceTXID: src, SequenceNumber: 0xffffffff})
		tx.AddOutput(&transaction.TransactionOutput{Satoshis: uint64(1000 - i), LockingScript: &script.Script{script.OpTRUE}})
		if err := j.Add(state2.Entry{Kind: state2.KindTree}, tx); err != nil {
			t.Fatal(err)
		}
		if err := j.Mark(tx.TxID().String(), state2.Broadcast, 0); err != nil {
			t.Fatal(err)
		}
		prev, ids = tx.TxID(), append(ids, tx.TxID().String())
	}
	if d := f.depth(ids[2], map[string]int{}); d != 3 {
		t.Fatalf("depth %d, want 3", d)
	}
	if err := j.MarkVoid(ids[0], "lost", 1); err != nil {
		t.Fatal(err)
	}
	if d := f.depth(ids[2], map[string]int{}); d != tooDeep {
		t.Fatalf("depth over a void ancestor %d, want tooDeep", d)
	}
}

// A return pays at least the dust an output must reach after its fee.
func TestReturnAmountDust(t *testing.T) {
	dust := returnFees.Dust
	for _, c := range []struct {
		total, fee uint64
		ok         bool
	}{{100, 100, false}, {99, 100, false}, {100 + dust - 1, 100, false}, {100 + dust, 100, true}} {
		got, err := returnAmount(c.total, c.fee)
		if (err == nil) != c.ok || (c.ok && got != c.total-c.fee) {
			t.Fatalf("returnAmount(%d, %d) = %d, %v", c.total, c.fee, got, err)
		}
	}
}
