package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/headers"
	"github.com/lightwebinc/bcommon/nodeapi"
)

// payWallet is a wallet whose createAction pays the one output asked, from
// nothing: enough for the funder, which only reads the output back.
type payWallet struct {
	*wallet.CompletedProtoWallet
	pays atomic.Int32
}

func (w *payWallet) CreateAction(_ context.Context, a wallet.CreateActionArgs, _ string) (*wallet.CreateActionResult, error) {
	n := w.pays.Add(1)
	tx := transaction.NewTransaction()
	id := chainhash.Hash{byte(n)}
	tx.AddInput(&transaction.TransactionInput{SourceTXID: &id, SequenceNumber: 0xffffffff})
	o := a.Outputs[0]
	s := script.Script(o.LockingScript)
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: o.Satoshis, LockingScript: &s})
	tx.Inputs[0].SourceTransaction = nil
	beef, err := tx.AtomicBEEF(true)
	if err != nil {
		return nil, err
	}
	return &wallet.CreateActionResult{Txid: *tx.TxID(), Tx: beef}, nil
}

// TestFunderKeepsWalletPayment: a coin the wallet paid survives the
// process that asked for it (a crash before its spender is journaled) and
// is used again, not paid for twice.
func TestFunderKeepsWalletPayment(t *testing.T) {
	ctx := context.Background()
	pw, err := wallet.NewCompletedProtoWallet(priv(1))
	if err != nil {
		t.Fatal(err)
	}
	w := &payWallet{CompletedProtoWallet: pw}
	coins := filepath.Join(t.TempDir(), coinsFile)
	f1 := &WalletFunder{W: w, Originator: "test", Amount: 2000, Coins: coins}
	in1, _, err := f1.Fee(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The process ends before the spender reaches the journal.
	f2 := &WalletFunder{W: w, Originator: "test", Amount: 2000, Coins: coins}
	in2, _, err := f2.Fee(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if w.pays.Load() != 1 || *in2.Tx.TxID() != *in1.Tx.TxID() {
		t.Fatalf("the kept coin was not used again: %d payments", w.pays.Load())
	}
	// Within one process a coin is handed out once.
	if _, _, err := f2.Fee(ctx); err != nil || w.pays.Load() != 2 {
		t.Fatalf("second fee in one process: %d payments, %v", w.pays.Load(), err)
	}
}

// TestHeaderChainNoFallback: a header service whose header does not
// check is an error, never the node's hash; a native source needs
// -devchain; -devchain needs a native source and an asset view.
func TestHeaderChainNoFallback(t *testing.T) {
	var assetHits atomic.Int32
	asset := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assetHits.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(asset.Close)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	chain := &nodeapi.Sources{Spends: &nodeapi.Asset{Base: asset.URL}}

	svc := "chaintracks:" + bad.URL
	hc, err := headers.NewSource(svc)
	if err != nil {
		t.Fatal(err)
	}
	h, err := newHeaderChain(settings{HeaderURL: svc}, hc, chain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.HashAt(context.Background(), 5); err == nil || assetHits.Load() != 0 {
		t.Fatalf("a failed header read: err %v, asset asked %d times", err, assetHits.Load())
	}
	if _, err := newHeaderChain(settings{HeaderURL: svc, Devchain: true}, hc, chain); err == nil || !strings.Contains(err.Error(), "native") {
		t.Fatalf("-devchain with a header service: %v", err)
	}
	nc, _ := headers.NewSource(bad.URL)
	if _, err := newHeaderChain(settings{HeaderURL: bad.URL}, nc, chain); err == nil || !strings.Contains(err.Error(), "-devchain") {
		t.Fatalf("a native source without -devchain: %v", err)
	}
	if _, err := newHeaderChain(settings{HeaderURL: bad.URL, Devchain: true}, nc, &nodeapi.Sources{}); err == nil {
		t.Fatal("-devchain without an asset view")
	}
	d, err := newHeaderChain(settings{HeaderURL: bad.URL, Devchain: true}, nc, chain)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = d.HashAt(context.Background(), 5)
	if assetHits.Load() == 0 {
		t.Fatal("a devchain home did not ask its asset API")
	}
}
