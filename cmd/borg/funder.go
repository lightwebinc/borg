package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/internal/state2"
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
// to the same script, and the next fee spends that change once it has
// mined. With no such coin left, the wallet pays Amount to the script
// (createAction, the user asked first, as bcommon walletfund.Pay does)
// and that payment is the coin.
//
// The coins are found in the journal, which holds every transaction the
// engine built: an output to the fee script, of a mined entry, that no
// journaled transaction spends and this funder has not handed out.
type WalletFunder struct {
	W          wallet.Interface
	Originator string
	// Amount is what one wallet payment brings in, in satoshis.
	Amount uint64
	// Min is the least coin spent as a fee input; smaller change waits.
	// Zero is Amount/8.
	Min     uint64
	Journal *state2.Journal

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
	tx, vout, ok := f.change(lock)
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

// change is the largest unspent fee coin of a mined journal entry, at
// least Min.
func (f *WalletFunder) change(lock *script.Script) (*transaction.Transaction, uint32, bool) {
	if f.Journal == nil {
		return nil, 0, false
	}
	live := f.Journal.List(func(e state2.Entry) bool { return e.Status != state2.Void && e.Hex != "" })
	spent := map[string]bool{}
	var txs []*transaction.Transaction
	var mined []bool
	for _, e := range live {
		_, tx, ok := f.Journal.Get(e.Txid)
		if !ok || tx == nil {
			continue
		}
		for _, in := range tx.Inputs {
			if in.SourceTXID != nil {
				spent[outpoint(*in.SourceTXID, in.SourceTxOutIndex)] = true
			}
		}
		txs = append(txs, tx)
		mined = append(mined, e.Status == state2.Mined)
	}
	var best *transaction.Transaction
	var bestVout uint32
	var bestSats uint64
	for i, tx := range txs {
		if !mined[i] {
			continue
		}
		for v, o := range tx.Outputs {
			op := outpoint(*tx.TxID(), uint32(v)) //nolint:gosec // outputs are few
			if o.LockingScript == nil || !bytes.Equal(*o.LockingScript, *lock) || spent[op] || f.handed[op] {
				continue
			}
			if o.Satoshis >= f.min() && o.Satoshis > bestSats {
				best, bestVout, bestSats = tx, uint32(v), o.Satoshis //nolint:gosec // outputs are few
			}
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
