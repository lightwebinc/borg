package nodespend_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/nodeapi"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/nodespend"
	"github.com/lightwebinc/borg/reader"
)

var ctx = context.Background()

// node is a backend whose tip moves between the tip read and the spend
// answer, as a real node's can.
type node struct {
	tipHash   chainhash.Hash
	tipHeight uint32
	// after is applied once the tip is read: the chain moves on.
	after   func(n *node)
	spender map[string]string
	mined   map[string]bool
	raw     map[string][]byte
	err     error
	order   []string
}

func (n *node) Tip(context.Context) (chainhash.Hash, uint32, error) {
	n.order = append(n.order, "tip")
	h, t := n.tipHash, n.tipHeight
	if n.after != nil {
		n.after(n)
	}
	return h, t, nil
}

func (n *node) Spender(_ context.Context, txid string, vout uint32) (string, error) {
	n.order = append(n.order, "spender")
	if n.err != nil {
		return "", n.err
	}
	return n.spender[fmt.Sprintf("%s:%d", txid, vout)], nil
}

func (n *node) Proof(_ context.Context, txid string) (*transaction.MerklePath, uint32, error) {
	if !n.mined[txid] {
		return nil, 0, nodeapi.ErrNotMined
	}
	h, _ := chainhash.NewHashFromHex(txid)
	yes := true
	return transaction.NewMerklePath(500, [][]*transaction.PathElement{{{Offset: 0, Hash: h, Txid: &yes}}}), 500, nil
}

func (n *node) TxRaw(_ context.Context, txid string) ([]byte, error) {
	if b, ok := n.raw[txid]; ok {
		return b, nil
	}
	return nil, nodeapi.ErrTxNotFound
}

func spendTx(o [borgrec.OriginLen]byte) *transaction.Transaction {
	tx := transaction.NewTransaction()
	h := chainhash.Hash(o[:32])
	tx.AddInput(&transaction.TransactionInput{SourceTXID: &h, SourceTxOutIndex: 3})
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: &script.Script{0x6a}})
	tx.Inputs[0].UnlockingScript = &script.Script{}
	return tx
}

func outpoint() [borgrec.OriginLen]byte {
	var t [32]byte
	t[0], t[31] = 0xab, 0xcd
	return borgrec.Outpoint(t, 3)
}

func key(o [borgrec.OriginLen]byte) string { return chainhash.Hash(o[:32]).String() + ":3" }

func newNode() *node {
	return &node{tipHash: chainhash.Hash{1}, tipHeight: 100, spender: map[string]string{}, mined: map[string]bool{}, raw: map[string][]byte{}}
}

func source(n *node) *nodespend.Source {
	return &nodespend.Source{Spends: n, Tip: n, Tx: n, Proofs: n}
}

// "Unspent" is as of the tip read BEFORE the question, never one read
// after it, which the answer may not have seen.
func TestUnspentAsOfTipBefore(t *testing.T) {
	n := newNode()
	n.after = func(n *node) { n.tipHash, n.tipHeight = chainhash.Hash{2}, 101 }
	s, err := source(n).Spend(ctx, outpoint())
	if err != nil || s.Spent || s.AsOfHeight != 100 || s.AsOf != (chainhash.Hash{1}) || s.Pending {
		t.Fatalf("got %+v %v", s, err)
	}
	if len(n.order) != 2 || n.order[0] != "tip" || n.order[1] != "spender" {
		t.Fatalf("order %v", n.order)
	}
}

func TestSpentMined(t *testing.T) {
	n := newNode()
	o := outpoint()
	by := spendTx(o)
	n.spender[key(o)] = by.TxID().String()
	n.mined[by.TxID().String()] = true
	n.raw[by.TxID().String()] = by.Bytes()
	s, err := source(n).Spend(ctx, o)
	if err != nil || !s.Spent || s.Txid != borgrec.Txid(by) || s.By == nil || s.By.MerklePath == nil || s.By.TxID().String() != by.TxID().String() {
		t.Fatalf("got %+v %v", s, err)
	}
	// Bytes the node answers that are not the spender are dropped, the
	// txid kept: the reader asks its hosts.
	n.raw[by.TxID().String()] = spendTx(borgrec.Outpoint([32]byte{9}, 0)).Bytes()
	s, err = source(n).Spend(ctx, o)
	if err != nil || !s.Spent || s.By != nil {
		t.Fatalf("other bytes: %+v %v", s, err)
	}
}

// An unmined spend moves nothing: unspent as of the tip, pending.
func TestSpentUnmined(t *testing.T) {
	n := newNode()
	o := outpoint()
	n.spender[key(o)] = spendTx(o).TxID().String()
	s, err := source(n).Spend(ctx, o)
	if err != nil || s.Spent || !s.Pending || s.AsOfHeight != 100 {
		t.Fatalf("got %+v %v", s, err)
	}
}

// Without a proof source the spender is named by txid alone.
func TestSpentNoProofs(t *testing.T) {
	n := newNode()
	o := outpoint()
	by := spendTx(o)
	n.spender[key(o)] = by.TxID().String()
	s, err := (&nodespend.Source{Spends: n, Tip: n}).Spend(ctx, o)
	if err != nil || !s.Spent || s.By != nil || s.Txid != borgrec.Txid(by) {
		t.Fatalf("got %+v %v", s, err)
	}
}

func TestErrors(t *testing.T) {
	n := newNode()
	n.err = fmt.Errorf("%w: down", nodeapi.ErrSpendUnknown)
	if _, err := source(n).Spend(ctx, outpoint()); !errors.Is(err, nodeapi.ErrSpendUnknown) {
		t.Fatalf("got %v", err)
	}
	if _, err := (&nodespend.Source{Spends: newNode()}).Spend(ctx, outpoint()); !errors.Is(err, nodespend.ErrNoSource) {
		t.Fatalf("no tip: %v", err)
	}
	n = newNode()
	n.spender[key(outpoint())] = "not a txid"
	if _, err := source(n).Spend(ctx, outpoint()); err == nil {
		t.Fatal("a spender that is not a txid")
	}
}

type fixed struct {
	s   reader.Spend
	err error
}

func (f fixed) Spend(context.Context, [borgrec.OriginLen]byte) (reader.Spend, error) {
	return f.s, f.err
}

func proven(tx *transaction.Transaction) reader.Spend {
	tx.MerklePath = &transaction.MerklePath{BlockHeight: 99}
	return reader.Spend{Spent: true, Txid: [32]byte(*tx.TxID()), By: tx}
}

// A "spent" counts only with a spender the reader can check; one honest
// source is enough, against any number of liars.
func TestSpenders(t *testing.T) {
	low := fixed{s: reader.Spend{AsOfHeight: 90}}
	high := fixed{s: reader.Spend{AsOfHeight: 100}}
	pend := fixed{s: reader.Spend{AsOfHeight: 80, Pending: true}}
	good := proven(spendTx(outpoint()))
	withTx := fixed{s: good}
	bare := fixed{s: reader.Spend{Spent: true, Txid: good.Txid}}
	unproven := spendTx(outpoint())
	noProof := fixed{s: reader.Spend{Spent: true, Txid: [32]byte(*unproven.TxID()), By: unproven}}
	wrongID := fixed{s: reader.Spend{Spent: true, Txid: [32]byte{1}, By: good.By}}
	var other [32]byte
	other[0] = 0xee
	elsewhere := proven(spendTx(borgrec.Outpoint(other, 3)))
	notSpending := fixed{s: elsewhere}
	down := fixed{err: errors.New("down")}
	unspent100 := func(s reader.Spend, e error) bool { return e == nil && !s.Spent && s.AsOfHeight == 100 }
	for name, c := range map[string]struct {
		ss   nodespend.Spenders
		want func(reader.Spend, error) bool
	}{
		"highest unspent":         {nodespend.Spenders{low, high}, unspent100},
		"a lagging source last":   {nodespend.Spenders{high, low}, unspent100},
		"verified spent wins":     {nodespend.Spenders{high, withTx, low}, func(s reader.Spend, e error) bool { return e == nil && s.Spent && s.By == good.By }},
		"after a bare spent":      {nodespend.Spenders{bare, withTx}, func(s reader.Spend, e error) bool { return e == nil && s.By == good.By }},
		"bare spent is no answer": {nodespend.Spenders{bare, high}, unspent100},
		"no proof is no answer":   {nodespend.Spenders{noProof, high}, unspent100},
		"wrong txid is no answer": {nodespend.Spenders{wrongID, high}, unspent100},
		"not spending o":          {nodespend.Spenders{notSpending, high}, unspent100},
		"only liars":              {nodespend.Spenders{bare, noProof}, func(_ reader.Spend, e error) bool { return errors.Is(e, nodespend.ErrUnverified) }},
		"pending kept":            {nodespend.Spenders{high, pend}, func(s reader.Spend, e error) bool { return e == nil && s.AsOfHeight == 100 && s.Pending }},
		"one down":                {nodespend.Spenders{down, low}, func(s reader.Spend, e error) bool { return e == nil && s.AsOfHeight == 90 }},
		"all down":                {nodespend.Spenders{down, down}, func(_ reader.Spend, e error) bool { return e != nil }},
		"none":                    {nodespend.Spenders{}, func(_ reader.Spend, e error) bool { return errors.Is(e, nodespend.ErrNoSource) }},
	} {
		if s, err := c.ss.Spend(ctx, outpoint()); !c.want(s, err) {
			t.Errorf("%s: %+v %v", name, s, err)
		}
	}
	if nodespend.Verifiable(reader.Spend{By: good.By, Txid: good.Txid}, outpoint()) {
		t.Error("an unspent answer is verifiable")
	}
}
