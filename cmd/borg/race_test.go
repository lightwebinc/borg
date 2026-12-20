package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/internal/state2"
	"github.com/lightwebinc/borg/reader"
)

// walletRig is a rig whose homes pay fees as a real home does: a
// WalletFunder on the home's journal and coins file, the wallet of key 1
// paying each coin, the chain view the world's.
func walletRig(t *testing.T) (*rig, *payWallet) {
	r := newRig(t)
	pw, err := wallet.NewCompletedProtoWallet(priv(1))
	if err != nil {
		t.Fatal(err)
	}
	w := &payWallet{CompletedProtoWallet: pw}
	x := r.x
	openWallet = func(string, time.Duration) (wallet.Interface, error) { return w, nil }
	openBackends = func(_ context.Context, s settings, j *state2.Journal) (*backends, error) {
		f := &WalletFunder{W: w, Originator: Originator, Amount: defaultFeeAmount, Journal: j,
			Coins: filepath.Join(s.dir, coinsFile), Spends: []reader.Spends{x.w.Spends()}, Tip: x.w.Headers().CurrentHeight}
		return &backends{w: w, net: x, hosts: x.clients(), headers: x.w.Headers(), spends: x.w.Spends(), funder: f}, nil
	}
	return r, w
}

// voidTokens is the home's void tokens.
func voidTokens(t *testing.T, home string) []state2.Entry {
	t.Helper()
	j, err := state2.Open(filepath.Join(home, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	return j.List(func(e state2.Entry) bool { return e.Kind == state2.KindToken && e.Status == state2.Void })
}

// feeOf is the fee input (the last) of a journaled transaction.
func feeOf(t *testing.T, home, txid string) (chainhash.Hash, uint32) {
	t.Helper()
	j, err := state2.Open(filepath.Join(home, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	_, tx, ok := j.Get(txid)
	if !ok || tx == nil {
		t.Fatalf("%s is not journaled", txid)
	}
	in := tx.Inputs[len(tx.Inputs)-1]
	return *in.SourceTXID, in.SourceTxOutIndex
}

// pool is every fee coin a fresh funder on the home hands out before the
// wallet is asked to pay (that payment is kept, as a home keeps it).
func pool(t *testing.T, r *rig, w *payWallet, home string) map[string]bool {
	t.Helper()
	j, err := state2.Open(filepath.Join(home, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	f := &WalletFunder{W: w, Originator: Originator, Amount: defaultFeeAmount, Journal: j,
		Coins: filepath.Join(home, coinsFile), Spends: []reader.Spends{r.x.w.Spends()}, Tip: r.x.w.Headers().CurrentHeight}
	out := map[string]bool{}
	for pays := w.pays.Load(); w.pays.Load() == pays; {
		in, _, err := f.Fee(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if w.pays.Load() == pays {
			out[outpoint(*in.Tx.TxID(), in.Vout)] = true
		}
	}
	return out
}

// TestRaceLoserConfirms (R20 part 2): two homes of one wallet change the
// organization at once and exactly one lands. The loser's token is
// refused and made void; the chain shows its input spent by the winner,
// mined, so the void is final and borg confirm on the losing home ends 0
// rather than exit 3 for ever. Its fee coin, spent only by the void
// token, goes back to the pool only while the chain shows it unspent,
// and is used once: by the loser's change run again, which lands on the
// new tip.
func TestRaceLoserConfirms(t *testing.T) {
	r, w := walletRig(t)
	h1 := r.home
	r.must("-hall", testHall, "init")
	r.must("org", "create", "acme")
	r.must("group", "create", "team")
	h2 := filepath.Join(t.TempDir(), "h2")
	r.home = h2
	r.must("-hall", testHall, "init")
	r.want(exitOK, "name     acme", "org", "show", "-name", "acme")
	r.must("group", "create", "warm") // h2's own tree, mined

	// the race: both build on the same tip, the first broadcast wins
	r.x.hold = true
	r.home = h1
	r.want(exitIncomplete, "once it mines", "group", "create", "race-a")
	r.home = h2
	if c, o, e := r.run("group", "create", "race-b"); c == exitOK {
		t.Fatalf("the loser's change went through: %s%s", o, e)
	}
	r.x.mine()
	r.home = h1
	r.want(exitOK, "confirmed", "confirm")

	// the loser: void, still counted while the winner is shallow, then
	// final FinalDepth blocks on, and confirm ends 0
	r.home = h2
	r.want(exitIncomplete, "", "confirm")
	r.want(exitIncomplete, "1 still unconfirmed: waiting for the winning transaction to be 6 blocks deep", "confirm")
	r.x.blocks(engine2.FinalDepth)
	code := -1
	for i := 0; i < 3 && code != exitOK; i++ {
		code, _, _ = r.run("confirm")
	}
	if code != exitOK {
		_, o, e := r.run("confirm")
		t.Fatalf("the loser's confirm never ends 0: %s%s", o, e)
	}
	voids := voidTokens(t, h2)
	if len(voids) != 1 || !voids[0].Final {
		t.Fatalf("the loser's journal holds %d void tokens, want 1 final: %+v", len(voids), voids)
	}
	feeTx, feeVout := feeOf(t, h2, voids[0].Txid)

	// the pool: the coin comes back only while the chain shows it unspent
	op := outpoint(feeTx, feeVout)
	if p := pool(t, r, w, h2); !p[op] {
		t.Fatalf("the void token's fee coin %s is not in the pool: %v", op, p)
	}
	r.x.w.Unmined(borgrec.Outpoint([32]byte(feeTx), feeVout))
	if p := pool(t, r, w, h2); p[op] {
		t.Fatalf("a fee coin with an unmined spend pending went back to the pool: %v", p)
	}

	// the loser runs its change again: it lands on the new tip
	r.want(exitIncomplete, "once it mines", "group", "create", "race-b")
	r.x.mine()
	r.want(exitOK, "confirmed", "confirm")
	r.home = h1
	r.want(exitOK, "confirmed", "confirm")
	o := r.must("org", "show")
	for _, g := range []string{" race-a ", " race-b ", " team ", " warm "} {
		if !strings.Contains(o, g) {
			t.Fatalf("group%s missing after the rerun: %s", g, o)
		}
	}
	if n := len(voidTokens(t, h1)); n != 0 {
		t.Fatalf("the winner holds %d void tokens", n)
	}
}

// spendsAnswer answers every outpoint the same.
type spendsAnswer struct {
	a   reader.Spend
	err error
}

func (s spendsAnswer) Spend(context.Context, [borgrec.OriginLen]byte) (reader.Spend, error) {
	return s.a, s.err
}

// TestFunderVoidCoinNeedsTheChain: a kept coin that only a void entry
// spent goes back to the pool only when every chain view answers it
// unspent as of the tip or later with no spend pending. A stale answer, a
// spent or pending one, an error, one view of two disagreeing, no view or
// no tip keeps it out (the wallet pays a new coin instead).
func TestFunderVoidCoinNeedsTheChain(t *testing.T) {
	ctx := context.Background()
	pw, err := wallet.NewCompletedProtoWallet(priv(1))
	if err != nil {
		t.Fatal(err)
	}
	w := &payWallet{CompletedProtoWallet: pw}
	dir := t.TempDir()
	j, err := state2.Open(filepath.Join(dir, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	coins := filepath.Join(dir, coinsFile)
	first := &WalletFunder{W: w, Originator: "test", Amount: 2000, Journal: j, Coins: coins}
	in, _, err := first.Fee(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// a token spent the coin and was made void
	spender := transaction.NewTransaction()
	spender.AddInput(&transaction.TransactionInput{SourceTXID: in.Tx.TxID(), SourceTxOutIndex: in.Vout, SequenceNumber: 0xffffffff})
	spender.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: &script.Script{script.OpTRUE}})
	if err := j.Add(state2.Entry{Kind: state2.KindToken}, spender); err != nil {
		t.Fatal(err)
	}
	if err := j.MarkVoid(spender.TxID().String(), "lost a race", 100); err != nil {
		t.Fatal(err)
	}
	tip := func(context.Context) (uint32, error) { return 100, nil }
	fresh := spendsAnswer{a: reader.Spend{AsOfHeight: 100}}
	for _, c := range []struct {
		name   string
		spends []reader.Spends
		tip    func(context.Context) (uint32, error)
		back   bool
	}{
		{"fresh unspent", []reader.Spends{fresh}, tip, true},
		{"both views agree", []reader.Spends{fresh, fresh}, tip, true},
		{"stale", []reader.Spends{spendsAnswer{a: reader.Spend{AsOfHeight: 99}}}, tip, false},
		{"spent", []reader.Spends{spendsAnswer{a: reader.Spend{Spent: true}}}, tip, false},
		{"pending", []reader.Spends{spendsAnswer{a: reader.Spend{AsOfHeight: 100, Pending: true}}}, tip, false},
		{"error", []reader.Spends{spendsAnswer{err: errors.New("down")}}, tip, false},
		{"one view of two spent", []reader.Spends{fresh, spendsAnswer{a: reader.Spend{Spent: true}}}, tip, false},
		{"one view of two lagging", []reader.Spends{fresh, spendsAnswer{a: reader.Spend{AsOfHeight: 98}}}, tip, false},
		{"one view of two erring", []reader.Spends{spendsAnswer{err: errors.New("down")}, fresh}, tip, false},
		{"no view", nil, tip, false},
		{"no tip", []reader.Spends{fresh}, nil, false},
		{"tip down", []reader.Spends{fresh}, func(context.Context) (uint32, error) { return 0, errors.New("down") }, false},
	} {
		f := &WalletFunder{W: w, Originator: "test", Amount: 2000, Journal: j, Coins: coins, Spends: c.spends, Tip: c.tip}
		got, _, err := f.Fee(ctx)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if back := *got.Tx.TxID() == *in.Tx.TxID() && got.Vout == in.Vout; back != c.back {
			t.Fatalf("%s: the coin back %v, want %v", c.name, back, c.back)
		}
	}
}
