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
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/chaintracker"

	"github.com/lightwebinc/bcommon/guard"
	"github.com/lightwebinc/bcommon/nodeapi"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/index"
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
	// Broadcasters are the nodes a mineable transaction goes to, all of
	// them at once; one acceptance is enough.
	Broadcasters []Broadcaster
	// Timeout bounds each node's answer to a broadcast; zero is
	// DefaultTimeout.
	Timeout time.Duration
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
	// KnownFor is the blocks an unmined transaction stays Known on a
	// Known source's word alone, from when this Net first saw it so;
	// past them it is not known, so Confirm broadcasts it again. Zero is
	// DefaultKnownFor.
	KnownFor uint32

	mu    sync.Mutex
	since map[chainhash.Hash]uint32 // first height seen known, unmined
}

// Defaults of Net's zero fields.
const (
	DefaultTimeout  = 30 * time.Second
	DefaultKnownFor = 6
	// MaxClocks bounds the KnownFor clocks held; past it the oldest go.
	MaxClocks = 4096
)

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
// (-26) refuse the bytes, unless the reason names missing inputs, an
// orphan (a parent the node has not seen), or the node's own state: a
// mempool conflict, a fee below its floor (a fee out of range is the
// bytes'), too little priority, a mempool chain too long. Everything else, missing or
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
	case strings.Contains(msg, "missing"), strings.Contains(msg, "orphan"),
		// the node's state, not the bytes: its mempool and fee floor
		strings.Contains(msg, "conflict"), strings.Contains(msg, "min fee"),
		strings.Contains(msg, "min relay fee"), strings.Contains(msg, "insufficient fee"),
		strings.Contains(msg, "priority"), strings.Contains(msg, "mempool chain"):
		return passing
	case code == -22, code == -26:
		return refused
	}
	return passing
}

// Broadcast sends tx to every broadcaster at once, each bounded by
// Timeout: nil when any takes it, ErrRefused when every one refuses its
// bytes, else a passing error.
func (n *Net) Broadcast(ctx context.Context, tx *transaction.Transaction) error {
	if len(n.Broadcasters) == 0 {
		return fmt.Errorf("%w: broadcast", ErrNoSource)
	}
	d := n.Timeout
	if d <= 0 {
		d = DefaultTimeout
	}
	errs := make([]error, len(n.Broadcasters))
	var wg sync.WaitGroup
	for i, b := range n.Broadcasters {
		wg.Add(1)
		go func(i int, b Broadcaster) {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, d)
			defer cancel()
			errs[i] = b.Submit(c, tx)
		}(i, b)
	}
	wg.Wait()
	took, all := 0, true
	for _, err := range errs {
		switch classify(err) {
		case accepted:
			took++
		case passing:
			all = false
		}
	}
	if took > 0 {
		n.forget(*tx.TxID())
		return nil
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
// gives one, tx's own included: the hosts admit a token only once it is
// mined, on its own proof, and check its sources by theirs. Each txid is
// looked up once.
func (n *Net) beef(ctx context.Context, tx *transaction.Transaction, sources []*transaction.Transaction) ([]byte, error) {
	proofs := map[chainhash.Hash]*transaction.MerklePath{}
	prove := func(t *transaction.Transaction) {
		if t.LockTime == borgrec.CarrierLockTime {
			// a carrier goes unproven, a predecessor even once mined:
			// the hosts refuse a proven one as beef (docs/host.md)
			t.MerklePath = nil
			return
		}
		id := *t.TxID()
		mp, seen := proofs[id]
		if !seen {
			mp, _, _ = n.proof(ctx, id)
			proofs[id] = mp
		}
		t.MerklePath = mp
	}
	t, err := transaction.NewTransactionFromBytes(tx.Bytes())
	if err != nil {
		return nil, err
	}
	prove(t)
	by := map[chainhash.Hash]*transaction.Transaction{}
	for _, s := range sources {
		c, err := transaction.NewTransactionFromBytes(s.Bytes())
		if err != nil {
			return nil, err
		}
		prove(c)
		by[*c.TxID()] = c
	}
	for _, in := range t.Inputs {
		if in.SourceTXID != nil {
			in.SourceTransaction = by[*in.SourceTXID]
		}
	}
	// A source that is no parent of tx (a group record past gseq 0 carries
	// its predecessor carrier and that one's tree) goes in the order given,
	// parents first, then tx: the SDK's merge would order them by map.
	parent := map[chainhash.Hash]bool{}
	for _, in := range t.Inputs {
		if in.SourceTXID != nil {
			parent[*in.SourceTXID] = true
		}
	}
	var order []*transaction.Transaction
	direct := true
	inOrder := map[chainhash.Hash]bool{}
	for _, s := range sources {
		id := *s.TxID()
		if inOrder[id] {
			continue // a source given twice goes once
		}
		inOrder[id] = true
		if !parent[id] {
			direct = false
		}
		order = append(order, by[id])
	}
	if !direct {
		return index.SubmissionBEEF(append(order, t)...)
	}
	// a proven transaction's sources are merged by hand: the SDK stops at
	// a proof, and the hosts still want each parent
	b := transaction.NewBeefV1()
	for _, in := range t.Inputs {
		if in.SourceTransaction == nil {
			continue
		}
		if _, err := b.MergeTransaction(in.SourceTransaction); err != nil {
			return nil, err
		}
	}
	if _, err := b.MergeTransaction(t); err != nil {
		return nil, err
	}
	return b.Bytes()
}

// Host answers to a submission.
const (
	admitted = iota // admitted now, or held already
	pending         // not admitted, not refused: missing, unmined, failed
	rejected        // the host refused the submission
)

// Submit sends tx, with its sources, to every host of hall at once: nil
// once Min hold it, ErrRefused once Min refuse it, else a passing error.
//
// The v2 host module refuses with a 4xx (ErrHost). An answer that admits
// nothing is a duplicate it already holds, or one it cannot admit yet (a
// token before its block, a parent unproven): held asks the host which.
// A 4xx naming something missing, or a 5xx, is passing: the BEEF may lack
// a proof a source had not given yet.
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
		class int
		err   error
	}
	out := make([]answer, len(n.Hosts))
	var wg sync.WaitGroup
	for i, c := range n.Hosts {
		wg.Add(1)
		go func(i int, c *hostclient.Client) {
			defer wg.Done()
			s, err := c.Submit(ctx, []string{topic}, beef)
			switch {
			case err != nil && hostRefused(err):
				out[i] = answer{rejected, err}
			case err != nil:
				out[i] = answer{pending, err}
			case len(s[topic].OutputsToAdmit) > 0:
				out[i] = answer{admitted, nil}
			default:
				ok, herr := held(ctx, c, hall, tx, sources)
				switch {
				case herr != nil:
					out[i] = answer{pending, herr}
				case ok:
					out[i] = answer{admitted, nil}
				default:
					out[i] = answer{pending, fmt.Errorf("netadapter: %s: not admitted yet", c.Base)}
				}
			}
		}(i, c)
	}
	wg.Wait()
	count := [3]int{}
	var errs []error
	for _, a := range out {
		count[a.class]++
		if a.err != nil {
			errs = append(errs, a.err)
		}
	}
	switch {
	case count[admitted] >= n.min():
		return nil
	case count[rejected] >= n.min():
		return fmt.Errorf("netadapter: %s: %d hosts refused it: %w: %w", tx.TxID(), count[rejected], engine2.ErrRefused, errors.Join(errs...))
	}
	return fmt.Errorf("netadapter: %s: %d of %d hosts hold it: %w", tx.TxID(), count[admitted], n.min(), errors.Join(errs...))
}

var (
	hostStatus = regexp.MustCompile(`status (\d{3}): `)
	borgReason = regexp.MustCompile(`"error":"refused: borg: refused, ([a-z-]+):`)
	spvReason  = regexp.MustCompile(`"error":"refused: SPV refused \(([a-z_]+)\)`)
)

// notTheBytes are the borg module's refusal reasons that judge the BEEF
// we built or the time, not the transaction: a missing or unproven piece
// (beef), a block not reached yet (unmined), the host's cap.
var notTheBytes = map[string]bool{"beef": true, "unmined": true, "cap": true}

// hostRefused is a refusal of the transaction by the v2 module, read by
// its machine reason: a 400 or 422 whose error is the borg module's final
// refusal ("borg: refused, <reason>") for a reason of the transaction's
// own, or an SPV refusal of a script. Everything else is passing: another
// status (429, 408, 413, 401...), a malformed BEEF (ours to build again),
// a host fee floor, an SPV structure or merkle refusal (a source or proof
// missing), a deferral ("not yet", a 503).
func hostRefused(err error) bool {
	if !errors.Is(err, hostclient.ErrHost) {
		return false
	}
	e := err.Error()
	m := hostStatus.FindStringSubmatch(e)
	if m == nil || (m[1] != "400" && m[1] != "422") {
		return false
	}
	if r := borgReason.FindStringSubmatch(e); r != nil {
		return !notTheBytes[r[1]]
	}
	if r := spvReason.FindStringSubmatch(e); r != nil {
		return r[1] == "script"
	}
	return false
}

// ours says the host's output is tx, byte for byte (hostclient derives
// the txid from the bytes; this does not lean on that).
func ours(o *hostclient.Output, tx *transaction.Transaction) bool {
	return o != nil && o.Tx != nil && bytes.Equal(o.Tx.Bytes(), tx.Bytes())
}

// held says whether the host holds tx already: a token by its txid, a
// carrier by its commitment. A test seam.
var held = func(ctx context.Context, c *hostclient.Client, hall string, tx *transaction.Transaction, sources []*transaction.Transaction) (bool, error) {
	id := borgrec.Txid(tx)
	if tx.LockTime != borgrec.CarrierLockTime {
		o, err := c.Token(ctx, hall, id)
		if err != nil {
			return false, err
		}
		return ours(o, tx), nil
	}
	var tree *transaction.Transaction
	for _, s := range sources {
		if len(tx.Inputs) == 1 && s.TxID().IsEqual(tx.Inputs[0].SourceTXID) {
			tree = s
		}
	}
	car, err := borgrec.CheckCarrierTx(tx, tree)
	if err != nil {
		return false, nil
	}
	got, err := c.Carrier(ctx, hall, car.Head.Origin, car.Commitment)
	return got != nil && borgrec.Txid(got) == id, err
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

// Proof is txid's proof from the first proof source whose proof the
// headers hold; nodeapi.ErrNotMined when every source answers not mined.
func (n *Net) Proof(ctx context.Context, txid chainhash.Hash) (*transaction.MerklePath, uint32, error) {
	return n.proof(ctx, txid)
}

// Status is mined (with its height) when a proof source gives a proof the
// headers hold, else known when any Known source holds it, for KnownFor
// blocks: a transaction a source holds but no block takes is let go, so
// Confirm sends it again (a broadcast taken restarts the clock). It is an error
// only when no source of either view answered.
func (n *Net) Status(ctx context.Context, txid chainhash.Hash) (engine2.TxStatus, error) {
	_, h, err := n.proof(ctx, txid)
	if err == nil {
		n.forget(txid)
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
			return engine2.TxStatus{Known: n.stillKnown(ctx, txid)}, nil
		}
		answered = true
	}
	if !answered {
		return engine2.TxStatus{}, fmt.Errorf("netadapter: status of %s: %w", txid, errors.Join(errs...))
	}
	return engine2.TxStatus{}, nil
}

// stillKnown starts txid's clock at the tip, or says whether it is still
// running. Without a tip it stays known.
func (n *Net) stillKnown(ctx context.Context, txid chainhash.Hash) bool {
	if n.Headers == nil {
		return true
	}
	tip, err := n.Headers.CurrentHeight(ctx)
	if err != nil {
		return true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.since == nil {
		n.since = map[chainhash.Hash]uint32{}
	}
	at, ok := n.since[txid]
	if !ok {
		if len(n.since) >= MaxClocks {
			n.dropOldest()
		}
		n.since[txid] = tip
		return true
	}
	k := n.KnownFor
	if k == 0 {
		k = DefaultKnownFor
	}
	return tip < at+k
}

// dropOldest lets the earliest clock go: that transaction is known again
// for KnownFor blocks, the worst a bound costs.
func (n *Net) dropOldest() {
	var old chainhash.Hash
	first := true
	for id, at := range n.since {
		if first || at < n.since[old] {
			old, first = id, false
		}
	}
	delete(n.since, old)
}

// forget stops txid's clock.
func (n *Net) forget(txid chainhash.Hash) {
	n.mu.Lock()
	delete(n.since, txid)
	n.mu.Unlock()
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
