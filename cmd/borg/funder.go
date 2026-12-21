package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	sighash "github.com/bsv-blockchain/go-sdk/transaction/sighash"
	"github.com/bsv-blockchain/go-sdk/transaction/template/p2pkh"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/walletfund"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/internal/state2"
	"github.com/lightwebinc/borg/reader"
)

// FeeProtocol is the BRC-42 protocol of the key borg's fee coins lock to:
// a child of the wallet's identity key, which only the wallet signs for.
var FeeProtocol = wallet.Protocol{SecurityLevel: wallet.SecurityLevelEveryAppAndCounterparty, Protocol: "borg fee"}

// FeeKeyID is the key id of that child.
const FeeKeyID = "1"

var yes = true

// WalletFunder pays the engine's fees from a BRC-100 wallet: no key is
// held here. A fee coin is a P2PKH output to a child of the wallet's
// identity key (FeeProtocol); the change of every transaction goes back
// to the same script, and the next fee spends that change: mined change
// first, else change the network took and has not mined yet, as long as
// the chain of unmined transactions it ends stays within UnminedDepth.
// With no such coin left, the wallet pays Amount to the script
// (createAction, the user asked first, as bcommon walletfund.Pay does)
// and that payment is the coin.
//
// The coins are found in the journal, which holds every transaction the
// engine built: an output to the fee script, of a mined entry, that no
// live journaled transaction spends and this funder has not handed out.
// A coin that only a void entry spent (a race lost, a rebuild) goes back
// to the pool once the chain shows it unspent (Spends): each coin is
// counted once, by the chain, never by the journal's guess.
type WalletFunder struct {
	W          wallet.Interface
	Originator string
	// Amount is what one wallet payment brings in, in satoshis.
	Amount uint64
	// Min is the least coin spent as a fee input; smaller change waits.
	// Zero is Amount/8.
	Min     uint64
	Journal *state2.Journal
	// Coins is the file each coin the wallet paid is kept in before it is
	// used: a coin whose spending transaction never reached the journal (a
	// crash, a build that failed) is found there and used again, never
	// paid for twice.
	Coins string
	// Spends are the chain views a coin a void entry spent is asked
	// about, and Tip the header tip: such a coin is used again only when
	// every view answers it unspent as of the tip or later, with no unmined
	// spend pending (the void transaction may still be in a mempool, or
	// mined after all). One view that lags, errs or disagrees keeps it out,
	// as does no view or no tip.
	Spends []reader.Spends
	Tip    func(context.Context) (uint32, error)
	// UnminedDepth caps the chain of unmined journaled transactions a fee
	// input may end: change of a transaction the network took (broadcast
	// or sent) is spent before it mines while that transaction and its
	// unmined journaled ancestors number at most this many. Zero is
	// DefaultUnminedDepth; below zero spends mined change only.
	UnminedDepth int

	mu     sync.Mutex
	lock   *script.Script
	handed map[string]bool // outpoints handed out by this process
}

var _ engine2.Funder = (*WalletFunder)(nil)

func outpoint(id chainhash.Hash, vout uint32) string { return fmt.Sprintf("%s:%d", id, vout) }

func (f *WalletFunder) args() wallet.EncryptionArgs {
	return wallet.EncryptionArgs{ProtocolID: FeeProtocol, KeyID: FeeKeyID, Counterparty: wallet.Counterparty{Type: wallet.CounterpartyTypeSelf}}
}

// Script is the fee coins' locking script.
func (f *WalletFunder) Script(ctx context.Context) (*script.Script, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.script(ctx)
}

func (f *WalletFunder) script(ctx context.Context) (*script.Script, error) {
	if f.lock != nil {
		return f.lock, nil
	}
	if f.W == nil {
		return nil, errors.New("funder: no wallet")
	}
	r, err := f.W.GetPublicKey(ctx, wallet.GetPublicKeyArgs{EncryptionArgs: f.args(), ForSelf: &yes}, f.Originator)
	if err != nil {
		return nil, fmt.Errorf("funder: the fee key: %w", err)
	}
	if r == nil || r.PublicKey == nil {
		return nil, errors.New("funder: the wallet gave no fee key")
	}
	addr, err := script.NewAddressFromPublicKey(r.PublicKey, true)
	if err != nil {
		return nil, err
	}
	if f.lock, err = p2pkh.Lock(addr); err != nil {
		return nil, err
	}
	return f.lock, nil
}

// DefaultUnminedDepth is the default UnminedDepth: well inside the 25
// unconfirmed ancestors the most cautious node policy still relays, so a
// chain borg builds never meets that limit, while a home that changes its
// organization a few times between blocks does not ask the wallet each
// time.
const DefaultUnminedDepth = 10

func (f *WalletFunder) unminedDepth() int {
	if f.UnminedDepth == 0 {
		return DefaultUnminedDepth
	}
	return f.UnminedDepth
}

// tooDeep stands for a chain that can never be a fee input's: one with a
// journaled ancestor the network has not taken (built) or never will (void).
const tooDeep = 1 << 30

// depth is the length of the chain of unmined journaled transactions that
// ends at txid: 0 when it is mined or not journaled (a wallet's payment),
// tooDeep when it or an ancestor is built or void. It counts journaled
// transactions only: a chain rooted in a wallet payment not yet mined (and
// whatever unmined parents the wallet built it on) is one or more longer
// than counted, which the cap's margin under 25 allows for.
func (f *WalletFunder) depth(txid string, memo map[string]int) int {
	if d, ok := memo[txid]; ok {
		return d
	}
	memo[txid] = tooDeep // a cycle, which no chain has, is never spent
	e, tx, ok := f.Journal.Get(txid)
	d := 0
	switch {
	case !ok || e.Status == state2.Mined:
	case tx == nil || e.Kind == state2.KindCarrier || (e.Status != state2.Broadcast && e.Status != state2.Sent):
		d = tooDeep
	default:
		up := 0
		for _, in := range tx.Inputs {
			if in.SourceTXID != nil {
				up = max(up, f.depth(in.SourceTXID.String(), memo))
			}
		}
		d = min(up+1, tooDeep)
	}
	memo[txid] = d
	return d
}

func (f *WalletFunder) min() uint64 {
	if f.Min > 0 {
		return f.Min
	}
	return f.Amount / 8
}

// Fee is one fee input and the change script.
func (f *WalletFunder) Fee(ctx context.Context) (mint.Input, *script.Script, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lock, err := f.script(ctx)
	if err != nil {
		return mint.Input{}, nil, err
	}
	if f.handed == nil {
		f.handed = map[string]bool{}
	}
	tx, vout, ok := f.change(ctx, lock)
	if !ok {
		tx, vout, ok = f.kept(ctx, lock)
	}
	if !ok {
		if f.Amount == 0 {
			return mint.Input{}, nil, errors.New("funder: no fee coin, and no amount to ask the wallet for")
		}
		p, err := walletfund.Pay(ctx, f.W, f.Originator, lock, f.Amount, "borg fees")
		if err != nil {
			return mint.Input{}, nil, err
		}
		if tx, err = transaction.NewTransactionFromBEEF(p.BEEF); err != nil {
			return mint.Input{}, nil, fmt.Errorf("funder: the wallet's payment: %w", err)
		}
		if vout, ok = paysTo(tx, lock); !ok {
			return mint.Input{}, nil, errors.New("funder: the wallet's payment does not pay the fee script")
		}
		if err := f.keep(tx); err != nil {
			return mint.Input{}, nil, fmt.Errorf("funder: keep the wallet's payment %s (it is the wallet's to recover): %w", tx.TxID(), err)
		}
	}
	f.handed[outpoint(*tx.TxID(), vout)] = true
	return mint.Input{Tx: tx, Vout: vout, Unlocker: &feeUnlock{ctx: ctx, f: f}}, lock, nil
}

func paysTo(tx *transaction.Transaction, lock *script.Script) (uint32, bool) {
	for i, o := range tx.Outputs {
		if o.LockingScript != nil && bytes.Equal(*o.LockingScript, *lock) {
			return uint32(i), true //nolint:gosec // outputs are few
		}
	}
	return 0, false
}

// keptCoin is one line of the Coins file.
type keptCoin struct {
	Txid string `json:"txid"`
	Hex  string `json:"hex"`
}

// keep appends a wallet payment to the Coins file and syncs it.
func (f *WalletFunder) keep(tx *transaction.Transaction) error {
	if f.Coins == "" {
		return nil
	}
	b, err := json.Marshal(keptCoin{Txid: tx.TxID().String(), Hex: tx.Hex()})
	if err != nil {
		return err
	}
	fh, err := os.OpenFile(f.Coins, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := fh.Write(append(b, '\n')); err != nil {
		_ = fh.Close()
		return err
	}
	if err := fh.Sync(); err != nil {
		_ = fh.Close()
		return err
	}
	return fh.Close()
}

// kept is the largest wallet payment in the Coins file that no live
// journal entry spends and this process has not handed out.
func (f *WalletFunder) kept(ctx context.Context, lock *script.Script) (*transaction.Transaction, uint32, bool) {
	if f.Coins == "" {
		return nil, 0, false
	}
	b, err := os.ReadFile(f.Coins)
	if err != nil {
		return nil, 0, false
	}
	spent, voided := f.spent()
	var best *transaction.Transaction
	var bestVout uint32
	var bestSats uint64
	for _, line := range strings.Split(string(b), "\n") {
		var c keptCoin
		if json.Unmarshal([]byte(line), &c) != nil {
			continue // a torn last line
		}
		tx, err := transaction.NewTransactionFromHex(c.Hex)
		if err != nil || tx.TxID().String() != c.Txid {
			continue
		}
		v, ok := paysTo(tx, lock)
		if !ok {
			continue
		}
		op := outpoint(*tx.TxID(), v)
		if spent[op] || f.handed[op] || (voided[op] && !f.unspent(ctx, *tx.TxID(), v, op)) {
			continue
		}
		if s := tx.Outputs[v].Satoshis; s > bestSats {
			best, bestVout, bestSats = tx, v, s
		}
	}
	return best, bestVout, best != nil
}

// spent is every outpoint a live journal entry spends, and every one a
// void entry spends (which the chain is asked about before it is used).
func (f *WalletFunder) spent() (spent, voided map[string]bool) {
	spent, voided = map[string]bool{}, map[string]bool{}
	if f.Journal == nil {
		return spent, voided
	}
	for _, e := range f.Journal.List(func(e state2.Entry) bool { return e.Hex != "" }) {
		if _, tx, ok := f.Journal.Get(e.Txid); ok && tx != nil {
			m := spent
			if e.Status == state2.Void {
				m = voided
			}
			for _, in := range tx.Inputs {
				if in.SourceTXID != nil {
					m[outpoint(*in.SourceTXID, in.SourceTxOutIndex)] = true
				}
			}
		}
	}
	return spent, voided
}

// unspent says every chain view shows txid:vout unspent as of the header
// tip or later, with no unmined spend pending, and that the journal, read
// again after the views answered, still has no live entry spending op (a
// void undone meanwhile). No answer, no view or no tip is not unspent.
func (f *WalletFunder) unspent(ctx context.Context, txid chainhash.Hash, vout uint32, op string) bool {
	if len(f.Spends) == 0 || f.Tip == nil {
		return false
	}
	tip, err := f.Tip(ctx)
	if err != nil || tip == 0 {
		return false
	}
	o := borgrec.Outpoint([32]byte(txid), vout)
	for _, s := range f.Spends {
		if s == nil {
			return false
		}
		a, err := s.Spend(ctx, o)
		if err != nil || a.Spent || a.Pending || a.AsOfHeight < tip {
			return false
		}
	}
	spent, _ := f.spent()
	return !spent[op]
}

// change is the largest unspent fee coin of a mined journal entry, at
// least Min; with none, the largest of an entry the network took and has
// not mined, within UnminedDepth.
func (f *WalletFunder) change(ctx context.Context, lock *script.Script) (*transaction.Transaction, uint32, bool) {
	if tx, v, ok := f.changeOf(ctx, lock, 0); ok {
		return tx, v, ok
	}
	if d := f.unminedDepth(); d > 0 {
		return f.changeOf(ctx, lock, d)
	}
	return nil, 0, false
}

// changeOf is change over mined entries (depth 0), or over entries the
// network took, whose unmined chain is at most depth long.
func (f *WalletFunder) changeOf(ctx context.Context, lock *script.Script, depth int) (*transaction.Transaction, uint32, bool) {
	if f.Journal == nil {
		return nil, 0, false
	}
	spent, voided := f.spent()
	memo := map[string]int{}
	var best *transaction.Transaction
	var bestVout uint32
	var bestSats uint64
	// List holds the journal's lock while it filters: the depth, which
	// reads the journal, is taken after.
	for _, e := range f.Journal.List(func(e state2.Entry) bool { return e.Hex != "" && (e.Status == state2.Mined) == (depth == 0) }) {
		if depth > 0 && f.depth(e.Txid, memo) > depth {
			continue
		}
		_, tx, ok := f.Journal.Get(e.Txid)
		if !ok || tx == nil {
			continue
		}
		for v, o := range tx.Outputs {
			op := outpoint(*tx.TxID(), uint32(v)) //nolint:gosec // outputs are few
			if o.LockingScript == nil || !bytes.Equal(*o.LockingScript, *lock) || spent[op] || f.handed[op] {
				continue
			}
			if o.Satoshis < f.min() || o.Satoshis <= bestSats {
				continue
			}
			if voided[op] && !f.unspent(ctx, *tx.TxID(), uint32(v), op) { //nolint:gosec // outputs are few
				continue
			}
			best, bestVout, bestSats = tx, uint32(v), o.Satoshis //nolint:gosec // outputs are few
		}
	}
	return best, bestVout, best != nil
}

// feeUnlock signs a fee input through the wallet.
type feeUnlock struct {
	ctx context.Context
	f   *WalletFunder
}

// sigHash is SIGHASH_ALL|FORKID.
const sigHash = sighash.All | sighash.ForkID

func (u *feeUnlock) Sign(tx *transaction.Transaction, i uint32) (*script.Script, error) {
	digest, err := tx.CalcInputSignatureHash(i, sigHash)
	if err != nil {
		return nil, err
	}
	r, err := u.f.W.CreateSignature(u.ctx, wallet.CreateSignatureArgs{EncryptionArgs: u.f.args(), HashToDirectlySign: digest}, u.f.Originator)
	if err != nil {
		return nil, fmt.Errorf("funder: signature: %w", err)
	}
	if r == nil || r.Signature == nil {
		return nil, errors.New("funder: the wallet gave no signature")
	}
	pk, err := u.f.W.GetPublicKey(u.ctx, wallet.GetPublicKeyArgs{EncryptionArgs: u.f.args(), ForSelf: &yes}, u.f.Originator)
	if err != nil {
		return nil, err
	}
	return unlocking(r.Signature, pk.PublicKey)
}

func unlocking(sig *ec.Signature, pub *ec.PublicKey) (*script.Script, error) {
	s := &script.Script{}
	if err := s.AppendPushData(append(sig.Serialize(), byte(sigHash))); err != nil {
		return nil, err
	}
	if err := s.AppendPushData(pub.Compressed()); err != nil {
		return nil, err
	}
	return s, nil
}

func (u *feeUnlock) EstimateLength(*transaction.Transaction, uint32) uint32 { return 107 }
