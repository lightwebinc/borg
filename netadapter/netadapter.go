// Package netadapter is engine2's Net over real backends: broadcast to
// one or more nodes (bcommon publish.RPCSettler), submission to a hall's
// hosts (hostclient), and the chain's views from several independent
// sources each (bcommon nodeapi, nodespend).
//
// It keeps the Net contract (internal/engine2): ErrRefused only for a
// refusal that depends on the bytes alone; a spender only when it is
// proven, mined, against the caller's own headers.
//
// What it cannot do yet, both bcommon follow-ups: a Status answered by a
// node alone (Known and Proofs today come from an asset or chain API, not
// the node RPC), and a second kind of broadcaster (Arcade); Broadcasters
// takes any number of nodes meanwhile.
package netadapter

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/chaintracker"

	"github.com/lightwebinc/bcommon/guard"
	"github.com/lightwebinc/bcommon/nodeapi"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/nodespend"
)

// MaxTx bounds a transaction read from a source.
const MaxTx = nodespend.MaxTx

// Broadcaster sends a transaction to a node: *publish.RPCSettler.
type Broadcaster interface {
	Submit(ctx context.Context, tx *transaction.Transaction) error
}

// Net is engine2.Net over real backends. Every list is of independent
// sources; each view needs at least one.
type Net struct {
	// Broadcasters are the nodes a mineable transaction goes to; one
	// acceptance is enough.
	Broadcasters []Broadcaster
	// Hosts are a hall's independent hosts (hostclient.Clients); a
	// submission counts once Min of them admit it.
	Hosts []*hostclient.Client
	// Min is the hosts that must admit a submission; zero is
	// hostclient.MinHosts.
	Min int
	// Headers are the caller's own header chain: every proof is checked
	// against them.
	Headers chaintracker.ChainTracker
	// Proofs say mined, with a proof (checked here).
	Proofs []nodeapi.ProofSource
	// Known say whether a source holds a transaction at all.
	Known []nodeapi.KnownSource
	// Tx give a transaction's bytes (checked against its txid).
	Tx []nodeapi.TxSource
	// Spends answer outpoints; only a verifiable, mined spender counts
	// (nodespend.Spenders' rule), and its proof is checked here.
	Spends nodespend.Spenders
}

var _ engine2.Net = (*Net)(nil)

// ErrNoSource is a view asked with no source for it.
var ErrNoSource = errors.New("netadapter: no source for this view")

var rpcCode = regexp.MustCompile(`rpc error (-?\d+): (.*)`)

// Refusal classes of a node's sendrawtransaction answer.
const (
	accepted = iota // taken, or already held
	refused         // refused for its bytes alone
	passing         // anything else: try again
)

// classify reads a node's answer. Already known or in the chain is an
// acceptance. RPC_DESERIALIZATION_ERROR (-22) and RPC_VERIFY_REJECTED
// (-26) refuse the bytes, unless the reason names missing inputs or an
// orphan (a parent the node has not seen). Everything else, missing or
// spent inputs (-25) included, is passing: a spent input is the chain's
// state, not the bytes', and the engine proves a conflict itself.
func classify(err error) int {
	if err == nil {
		return accepted
	}
	m := rpcCode.FindStringSubmatch(err.Error())
	if m == nil {
		return passing
	}
	code, _ := strconv.Atoi(m[1])
	msg := strings.ReplaceAll(strings.ToLower(m[2]), "-", " ")
	switch {
	case code == -27, strings.Contains(msg, "already known"), strings.Contains(msg, "already in"):
		return accepted
	case strings.Contains(msg, "missing"), strings.Contains(msg, "orphan"):
		return passing
	case code == -22, code == -26:
		return refused
	}
	return passing
}

// Broadcast sends tx to every broadcaster: nil once one takes it,
// ErrRefused when every one refuses its bytes, else a passing error.
func (n *Net) Broadcast(ctx context.Context, tx *transaction.Transaction) error {
	if len(n.Broadcasters) == 0 {
		return fmt.Errorf("%w: broadcast", ErrNoSource)
	}
	var errs []error
	all := true
	for _, b := range n.Broadcasters {
		err := b.Submit(ctx, tx)
		switch classify(err) {
		case accepted:
			return nil
		case refused:
			errs = append(errs, err)
		default:
			all = false
			errs = append(errs, err)
		}
	}
	if all {
		return fmt.Errorf("%w: %w", engine2.ErrRefused, errors.Join(errs...))
	}
	return errors.Join(errs...)
}

func (n *Net) min() int {
	if n.Min <= 0 {
		return hostclient.MinHosts
	}
	return n.Min
}

// beef is tx with its sources, each with its proof when a proof source
// gives one (the hosts check a mined source by it).
func (n *Net) beef(ctx context.Context, tx *transaction.Transaction, sources []*transaction.Transaction) ([]byte, error) {
	t, err := transaction.NewTransactionFromBytes(tx.Bytes())
	if err != nil {
		return nil, err
	}
	by := map[chainhash.Hash]*transaction.Transaction{}
	for _, s := range sources {
		c, err := transaction.NewTransactionFromBytes(s.Bytes())
		if err != nil {
			return nil, err
		}
		if mp, _, err := n.proof(ctx, *c.TxID()); err == nil {
			c.MerklePath = mp
		}
		by[*c.TxID()] = c
	}
	for _, in := range t.Inputs {
		if in.SourceTXID != nil {
			in.SourceTransaction = by[*in.SourceTXID]
		}
	}
	b := transaction.NewBeefV1()
	if _, err := b.MergeTransaction(t); err != nil {
		return nil, err
	}
	return b.Bytes()
}

// Submit sends tx, with its sources, to every host of hall at once: nil
// once Min admit it. When at least Min hosts answered and none admitted
// anything, it is ErrRefused (each judged the whole BEEF); otherwise a
// passing error.
func (n *Net) Submit(ctx context.Context, hall string, tx *transaction.Transaction, sources ...*transaction.Transaction) error {
	if len(n.Hosts) == 0 {
		return fmt.Errorf("%w: hosts", ErrNoSource)
	}
	beef, err := n.beef(ctx, tx, sources)
	if err != nil {
		return fmt.Errorf("netadapter: beef of %s: %w", tx.TxID(), err)
	}
	topic := borgrec.Topic(hall)
	type answer struct {
		admitted bool
		err      error
	}
	out := make([]answer, len(n.Hosts))
	var wg sync.WaitGroup
	for i, c := range n.Hosts {
		wg.Add(1)
		go func(i int, c *hostclient.Client) {
			defer wg.Done()
			s, err := c.Submit(ctx, []string{topic}, beef)
			out[i] = answer{admitted: err == nil && len(s[topic].OutputsToAdmit) > 0, err: err}
		}(i, c)
	}
	wg.Wait()
	admitted, answered := 0, 0
	var errs []error
	for _, a := range out {
		if a.err != nil {
			errs = append(errs, a.err)
			continue
		}
		answered++
		if a.admitted {
			admitted++
		}
	}
	switch {
	case admitted >= n.min():
		return nil
	case admitted == 0 && answered >= n.min():
		return fmt.Errorf("netadapter: %s: %d hosts admitted nothing: %w", tx.TxID(), answered, engine2.ErrRefused)
	}
	return fmt.Errorf("netadapter: %s: %d of %d hosts admitted it: %w", tx.TxID(), admitted, n.min(), errors.Join(errs...))
}

// proof is the first proof a source gives that the headers hold; ErrNotMined
// when every source answers not mined, an error when none answers.
func (n *Net) proof(ctx context.Context, txid chainhash.Hash) (*transaction.MerklePath, uint32, error) {
	if len(n.Proofs) == 0 || n.Headers == nil {
		return nil, 0, fmt.Errorf("%w: proofs and headers", ErrNoSource)
	}
	var errs []error
	notMined := 0
	for _, p := range n.Proofs {
		mp, h, err := nodeapi.Checked{Source: p, Headers: n.Headers}.Proof(ctx, txid.String())
		switch {
		case err == nil:
			return mp, h, nil
		case errors.Is(err, nodeapi.ErrNotMined):
			notMined++
		default:
			errs = append(errs, err)
		}
	}
	if notMined > 0 {
		return nil, 0, nodeapi.ErrNotMined
	}
	return nil, 0, errors.Join(errs...)
}

// Status is mined (with its height) when a proof source gives a proof the
// headers hold, else known when any Known source holds it. It is an error
// only when no source of either view answered.
func (n *Net) Status(ctx context.Context, txid chainhash.Hash) (engine2.TxStatus, error) {
	_, h, err := n.proof(ctx, txid)
	if err == nil {
		return engine2.TxStatus{Known: true, Mined: true, Height: h}, nil
	}
	answered := errors.Is(err, nodeapi.ErrNotMined)
	errs := []error{err}
	for _, k := range n.Known {
		ok, kerr := k.Known(ctx, txid.String())
		if kerr != nil {
			errs = append(errs, kerr)
			continue
		}
		if ok {
			return engine2.TxStatus{Known: true}, nil
		}
		answered = true
	}
	if !answered {
		return engine2.TxStatus{}, fmt.Errorf("netadapter: status of %s: %w", txid, errors.Join(errs...))
	}
	return engine2.TxStatus{}, nil
}

// Transaction is txid's transaction from the first source holding it
// (its bytes must hash to txid); nil when no source holds it.
func (n *Net) Transaction(ctx context.Context, txid chainhash.Hash) (*transaction.Transaction, error) {
	if len(n.Tx) == 0 {
		return nil, fmt.Errorf("%w: transactions", ErrNoSource)
	}
	raw, err := (&nodeapi.Sources{Tx: n.Tx}).TxRaw(ctx, txid.String())
	if nodeapi.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tx, err := guard.ParseTransaction(raw, MaxTx)
	if err != nil {
		return nil, err
	}
	if !tx.TxID().IsEqual(&txid) {
		return nil, fmt.Errorf("netadapter: a source answered %s for %s", tx.TxID(), txid)
	}
	return tx, nil
}

// SpentBy is the spender of txid:vout only when a source hands over a
// mined spender whose proof the headers hold. An unmined spend, a spend
// named without its transaction, and "unspent" are all not spent.
func (n *Net) SpentBy(ctx context.Context, txid chainhash.Hash, vout uint32) (chainhash.Hash, bool, error) {
	if len(n.Spends) == 0 || n.Headers == nil {
		return chainhash.Hash{}, false, fmt.Errorf("%w: spends and headers", ErrNoSource)
	}
	o := borgrec.Outpoint([32]byte(txid), vout)
	a, err := n.Spends.Spend(ctx, o)
	if err != nil {
		return chainhash.Hash{}, false, err
	}
	if !nodespend.Verifiable(a, o) {
		return chainhash.Hash{}, false, nil
	}
	by := chainhash.Hash(a.Txid)
	if err := nodeapi.CheckProof(ctx, a.By.MerklePath, by.String(), n.Headers); err != nil {
		return chainhash.Hash{}, false, err
	}
	return by, true, nil
}
