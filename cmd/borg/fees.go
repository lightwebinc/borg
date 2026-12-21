package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/template/p2pkh"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/walletfund"

	"github.com/lightwebinc/borg/internal/state2"
)

// returnsDir holds a notice per fee return: what the wallet is handed.
const returnsDir = "fee-returns"

// returnFees are the fees of a payment back to the wallet: the payment
// fees bcommon rules (floor 1 satoshi, the network's rate).
var returnFees = mint.PoolFees

var txidRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// feeCoin is one fee coin a return pays.
type feeCoin struct {
	tx   *transaction.Transaction
	vout uint32
}

func (c feeCoin) sats() uint64 { return c.tx.Outputs[c.vout].Satoshis }

// returnable is every fee coin of the home that is mined, unspent and not
// held by a journaled transaction: the change of mined entries (any size)
// and the wallet payments kept in the Coins file. A coin a void entry
// spent counts only as unspent shows it (unspent). mined says whether a
// wallet payment has a block; an unmined one stays for a later return.
func (f *WalletFunder) returnable(ctx context.Context, mined func(chainhash.Hash) bool) ([]feeCoin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lock, err := f.script(ctx)
	if err != nil {
		return nil, err
	}
	spent, voided := f.spent()
	seen := map[string]bool{}
	var out []feeCoin
	add := func(tx *transaction.Transaction, v uint32) {
		op := outpoint(*tx.TxID(), v)
		if seen[op] || spent[op] || f.handed[op] || (voided[op] && !f.unspent(ctx, *tx.TxID(), v, op)) {
			return
		}
		seen[op] = true
		out = append(out, feeCoin{tx: tx, vout: v})
	}
	if f.Journal != nil {
		for _, e := range f.Journal.List(func(e state2.Entry) bool { return e.Status == state2.Mined && e.Hex != "" }) {
			_, tx, ok := f.Journal.Get(e.Txid)
			if !ok || tx == nil {
				continue
			}
			for v, o := range tx.Outputs {
				if o.LockingScript != nil && o.LockingScript.Equals(lock) {
					add(tx, uint32(v)) //nolint:gosec // outputs are few
				}
			}
		}
	}
	if f.Coins != "" {
		b, err := os.ReadFile(f.Coins)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, line := range strings.Split(string(b), "\n") {
			var c keptCoin
			if json.Unmarshal([]byte(line), &c) != nil {
				continue
			}
			tx, err := transaction.NewTransactionFromHex(c.Hex)
			if err != nil || tx.TxID().String() != c.Txid {
				continue
			}
			if v, ok := paysTo(tx, lock); ok && mined(*tx.TxID()) {
				add(tx, v)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].sats() > out[j].sats() })
	return out, nil
}

// prover gives a mined transaction's proof (netadapter.Net).
type prover interface {
	Proof(ctx context.Context, txid chainhash.Hash) (*transaction.MerklePath, uint32, error)
}

// feeReturn is a fee return's notice: enough to hand the payment to the
// wallet again.
type feeReturn struct {
	Txid     string `json:"txid"`
	Satoshis uint64 `json:"satoshis"`
	Prefix   string `json:"derivation_prefix"`
	Suffix   string `json:"derivation_suffix"`
	Sender   string `json:"sender"`
	Beef     string `json:"beef"`
}

func returnPath(dir, txid string) string { return filepath.Join(dir, returnsDir, txid+".json") }

const feesReturnHelp = `usage: borg fees return [-yes]
       borg fees return -redeliver TXID

Pay every unspent fee coin of this home back to its wallet as one BRC-29
payment to the wallet's identity key, and hand it to the wallet
(internalizeAction). Only mined coins that no journaled transaction holds
are paid: change of a transaction not mined yet, and a wallet payment with
no block, wait for a later return. Run borg confirm first to count what
mined since. The next command that needs a fee asks the wallet for a new
coin.

Without -yes it prints what it would pay and spends nothing. With -yes the
payment is journaled before it is sent (borg confirm sends it again and
confirms it, as any transaction of the home) and its notice is written to
fee-returns/TXID.json; a hand-over the wallet refused is repeated with
-redeliver TXID.
`

func cmdFeesReturn(ctx context.Context, g *global, args []string) error {
	fs := flag.NewFlagSet("fees return", flag.ContinueOnError)
	fs.SetOutput(g.stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(g.stderr, feesReturnHelp) }
	yesFlag := fs.Bool("yes", false, "pay; without it, print what would be paid and spend nothing")
	redeliver := fs.String("redeliver", "", "hand an earlier return to the wallet again, by its txid")
	if err := fs.Parse(args); err != nil {
		return helpOrUsage(err)
	}
	if fs.NArg() > 0 {
		return usage("fees return takes flags only: it pays the home's own wallet")
	}
	if *redeliver != "" && (*yesFlag || !txidRE.MatchString(*redeliver)) {
		return usage("-redeliver takes a txid (64 lowercase hex digits) and no -yes")
	}
	e, err := g.open(ctx)
	if err != nil {
		return err
	}
	defer e.close()
	if *redeliver != "" {
		return handReturn(ctx, g, e.w, e.j, e.dir, *redeliver)
	}
	f, ok := e.funder.(*WalletFunder)
	if !ok {
		return usage("this home's fees are not paid by a wallet: nothing to return")
	}
	pr, ok := e.net.(prover)
	if !ok {
		return usage("this home's network gives no proofs: a return needs them")
	}
	// what mined since the last command counts
	if _, err := e.e.Confirm(ctx); err != nil {
		g.say("borg: confirm: %v", err)
	}
	mined := func(id chainhash.Hash) bool {
		st, err := e.net.Status(ctx, id)
		return err == nil && st.Mined
	}
	coins, err := f.returnable(ctx, mined)
	if err != nil {
		return err
	}
	// each coin is held to the chain: one a view shows spent stays out
	var live []feeCoin
	var total uint64
	for _, c := range coins {
		by, spentNow, err := e.net.SpentBy(ctx, *c.tx.TxID(), c.vout)
		switch {
		case err != nil:
			g.say("borg: fee coin %s: the chain view could not say it is unspent (%v): left out", outpoint(*c.tx.TxID(), c.vout), err)
		case spentNow:
			g.say("borg: fee coin %s is spent by %s: left out", outpoint(*c.tx.TxID(), c.vout), by)
		default:
			live, total = append(live, c), total+c.sats()
		}
	}
	if len(live) == 0 {
		return refused("no mined, unspent fee coin to return (change not mined yet waits: run borg confirm after the next block)")
	}
	recipient, err := walletfund.Identity(ctx, e.w, Originator)
	if err != nil {
		return err
	}
	fee, err := returnFees.For(10 + len(live)*150 + 34)
	if err != nil {
		return err
	}
	if _, err := returnAmount(total, fee); err != nil {
		return err
	}
	if !*yesFlag {
		g.out("would pay %d satoshis from %d fee coin(s) to the wallet (identity %s) as a BRC-29 payment, fee about %d satoshis", total-fee, len(live), recipient, fee)
		g.out("nothing was spent: run again with -yes")
		return nil
	}
	n := feeReturn{Sender: recipient}
	if n.Prefix, err = token(); err != nil {
		return err
	}
	if n.Suffix, err = token(); err != nil {
		return err
	}
	dest, err := returnDestination(ctx, e.w, recipient, n.Prefix, n.Suffix)
	if err != nil {
		return err
	}
	tx := transaction.NewTransaction()
	for _, c := range live {
		p, err := transaction.NewTransactionFromBytes(c.tx.Bytes())
		if err != nil {
			return err
		}
		if p.MerklePath, _, err = pr.Proof(ctx, *p.TxID()); err != nil {
			return fmt.Errorf("fee coin %s: its proof: %w: nothing is spent", outpoint(*p.TxID(), c.vout), err)
		}
		tx.AddInput(&transaction.TransactionInput{SourceTXID: p.TxID(), SourceTxOutIndex: c.vout, SourceTransaction: p,
			SequenceNumber: transaction.MaxTxInSequenceNum, UnlockingScriptTemplate: &feeUnlock{ctx: ctx, f: f}})
	}
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: total - fee, LockingScript: dest})
	// the fee is measured on the signed transaction, then signed again
	if err := tx.Sign(); err != nil {
		return err
	}
	if fee, err = returnFees.For(tx.Size() + 2*len(live)); err != nil {
		return err
	}
	pay, err := returnAmount(total, fee)
	if err != nil {
		return err
	}
	tx.Outputs[0].Satoshis = pay
	if err := tx.Sign(); err != nil {
		return err
	}
	beef, err := tx.AtomicBEEF(false)
	if err != nil {
		return err
	}
	n.Txid, n.Satoshis, n.Beef = tx.TxID().String(), tx.Outputs[0].Satoshis, hex.EncodeToString(beef)
	// the notice is written first, so a journaled return always has one;
	// a return the journal did not take is spent nowhere, and its notice
	// goes
	if err := writeReturn(e.dir, &n); err != nil {
		return fmt.Errorf("fee return %s: its notice: %w: nothing is spent", n.Txid, err)
	}
	if err := sendReturn(ctx, e, tx); err != nil {
		if _, _, ok := e.j.Get(n.Txid); !ok {
			_ = os.Remove(returnPath(e.dir, n.Txid))
			return fmt.Errorf("fee return %s was not journaled (%w): nothing is spent", n.Txid, err)
		}
		return incomplete("fee return %s is journaled and not yet taken by the network (%v): borg confirm sends it again; then borg fees return -redeliver %s", n.Txid, err, n.Txid)
	}
	g.out("%s: %d satoshis paid back to the wallet from %d fee coin(s), fee %d", n.Txid, n.Satoshis, len(live), fee)
	return handReturn(ctx, g, e.w, e.j, e.dir, n.Txid)
}

// sendReturn journals and sends a return (a test replaces it).
var sendReturn = func(ctx context.Context, e *env, tx *transaction.Transaction) error { return e.e.Return(ctx, tx) }

// returnAmount is what a return of total pays after fee: refused below
// the dust a payment output must reach.
func returnAmount(total, fee uint64) (uint64, error) {
	dust := returnFees.Dust
	if dust == 0 {
		dust = returnFees.Floor
	}
	if total <= fee || total-fee < dust {
		return 0, refused("the fee coins, %d satoshis, do not pay their own fee of %d satoshis and an output of at least %d", total, fee, dust)
	}
	return total - fee, nil
}

// token is a BRC-29 derivation part: padded base64 of 16 random bytes.
func token() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b[:]), nil
}

// returnDestination is the BRC-29 script paying the wallet whose identity
// is recipient, from that same identity: the key the wallet derives for
// itself under prefix and suffix.
func returnDestination(ctx context.Context, w wallet.Interface, recipient, prefix, suffix string) (*script.Script, error) {
	pub, err := ec.PublicKeyFromString(recipient)
	if err != nil {
		return nil, err
	}
	r, err := w.GetPublicKey(ctx, wallet.GetPublicKeyArgs{EncryptionArgs: wallet.EncryptionArgs{ProtocolID: bwallet.PaymentProtocol,
		KeyID: bwallet.PaymentKeyID(prefix, suffix), Counterparty: wallet.Counterparty{Type: wallet.CounterpartyTypeOther, Counterparty: pub}}}, Originator)
	if err != nil {
		return nil, fmt.Errorf("the payment key: %w", err)
	}
	if r == nil || r.PublicKey == nil {
		return nil, errors.New("the wallet gave no payment key")
	}
	addr, err := script.NewAddressFromPublicKey(r.PublicKey, true)
	if err != nil {
		return nil, err
	}
	return p2pkh.Lock(addr)
}

func writeReturn(dir string, n *feeReturn) error {
	p := returnPath(dir, n.Txid)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// handReturn hands a return to the wallet: the one its notice names, held
// to its own BEEF, only when the journal holds it taken or mined (never one
// void or not journaled), and only to the wallet it pays.
func handReturn(ctx context.Context, g *global, w wallet.Interface, j *state2.Journal, dir, txid string) error {
	ent, _, ok := j.Get(txid)
	if !ok || ent.Kind != state2.KindReturn || (ent.Status != state2.Broadcast && ent.Status != state2.Sent && ent.Status != state2.Mined) {
		return refused("fee return %s is not journaled, or not taken by the network, or void: nothing is handed over", txid)
	}
	b, err := os.ReadFile(returnPath(dir, txid))
	if errors.Is(err, os.ErrNotExist) {
		return usage("this home made no fee return %s", txid)
	}
	if err != nil {
		return err
	}
	var n feeReturn
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("%s: %w", returnPath(dir, txid), err)
	}
	beef, err := hex.DecodeString(n.Beef)
	if err != nil {
		return fmt.Errorf("fee return %s: its notice: %w", txid, err)
	}
	tx, err := transaction.NewTransactionFromBEEF(beef)
	if err != nil || n.Txid != txid || tx.TxID().String() != txid || len(tx.Outputs) != 1 || tx.Outputs[0].Satoshis != n.Satoshis {
		return refused("fee return %s: its notice does not hold its own payment: nothing is handed over", txid)
	}
	id, err := walletfund.Identity(ctx, w, Originator)
	if err != nil {
		return err
	}
	if id != n.Sender {
		return usage("fee return %s pays the wallet whose identity key is %s, and this wallet answers %s: hand it to that wallet", txid, n.Sender, id)
	}
	dest, err := returnDestination(ctx, w, id, n.Prefix, n.Suffix)
	if err != nil {
		return err
	}
	if !tx.Outputs[0].LockingScript.Equals(dest) {
		return refused("fee return %s: its output does not pay this wallet's BRC-29 key: nothing is handed over", txid)
	}
	if err := walletfund.Remit(ctx, w, Originator, beef, 0, n.Prefix, n.Suffix, n.Sender, "borg fee coins returned"); err != nil {
		return incomplete("fee return %s is paid on chain and the wallet did not take it (%v): nothing is lost; borg fees return -redeliver %s hands it over again", txid, err, txid)
	}
	g.out("the wallet took fee return %s", txid)
	return nil
}
