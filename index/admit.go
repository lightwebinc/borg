// Package index is the borg host for version 2 of the contract
// (docs/spec.md, docs/host.md): admission from the submission's bytes, the
// index that answers each organization's canonical tip and the state after
// it, retention, the lookup classes, and the journal a host rebuilds its
// index from. It reads borgrec's rules and decides nothing borgrec does not
// say, except what a host alone decides: what it keeps, and how it answers.
//
// Admission depends only on the submission's bytes and the host's headers.
// The canonical tip, the fold and the recovery choice are index rules, run
// over what the host has admitted; a reader runs them again over its own
// spend source and never takes a host's word for them.
package index

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/chaintracker"

	"github.com/lightwebinc/bcommon/chaintoken"
	"github.com/lightwebinc/bcommon/pushdrop"

	"github.com/lightwebinc/borg/borgrec"
)

// The refusals admission adds to borgrec's.
var (
	// ErrBEEF is a submission that is not exactly what its object needs.
	ErrBEEF = chaintoken.ErrBEEF
	// ErrUnmined is a proof that does not verify against the host's
	// headers. It is not final: the headers may not reach the block yet.
	ErrUnmined = errors.New("index: a proof does not verify against the host's headers")
	// ErrNotBorg is a transaction with no token or carrier output.
	ErrNotBorg = errors.New("index: the transaction is no borg token or carrier")
	// ErrWrongHall is a record of a hall other than the topic's.
	ErrWrongHall = errors.New("index: the record names another hall than the topic's")
	// ErrCap is an uncommitted carrier past the cap of its funding
	// outpoint. It is not final: a token that commits it lets it in.
	ErrCap = errors.New("index: the funding outpoint holds as many uncommitted carriers as a host keeps")
	// ErrHost is a host configuration or a previous coin out of range.
	ErrHost = errors.New("index: host configuration or previous coins out of range")
)

// Reasons are every label a host counts a refused submission by, in
// docs/host.md's order: the record rules, the transaction rules, and
// admission's own.
var Reasons = []string{
	"too-large", "cbor", "key-type", "magic", "missing", "type", "range", "identity", "hall", "name", "list", "chain",
	"signers", "set", "qualifier", "step", "authority", "lock", "signature", "signature-form", "unlock", "shape",
	"members", "fields", "entry", "grant-revocation", "grant-signature", "grant-reveal", "rotation", "count", "scope",
	"expiry", "role", "permission", "binding", "page", "mineable", "funding", "group-line",
	"beef", "unmined", "not-borg", "wrong-hall", "cap",
}

// NotYet are the reasons that are not final: the verdict can change with
// nothing but time or what else arrives.
var NotYet = map[string]bool{"unmined": true, "cap": true}

// Reason is the label a host counts the refusal err by; "other" is not a
// refusal but a fault.
func Reason(err error) string {
	switch {
	case errors.Is(err, ErrBEEF):
		return "beef"
	case errors.Is(err, ErrUnmined):
		return "unmined"
	case errors.Is(err, ErrNotBorg):
		return "not-borg"
	case errors.Is(err, ErrWrongHall):
		return "wrong-hall"
	case errors.Is(err, ErrCap):
		return "cap"
	case errors.Is(err, ErrHost):
		return "other"
	}
	return borgrec.Reason(err)
}

// TokenKind is which token rule admitted a token.
type TokenKind string

// The token kinds.
const (
	TokFirst    TokenKind = "first"
	TokStep     TokenKind = "step"
	TokRootStep TokenKind = "root-step"
	TokResume   TokenKind = "resume"
	TokRecovery TokenKind = "recovery"
)

// Host is what admission reads beyond the submission: the topic's hall, the
// host's headers, and its BEEF bound (chaintoken.DefaultMaxBEEF when zero).
type Host struct {
	Hall    string
	Headers chaintracker.ChainTracker
	MaxBEEF int
}

// Admission is what one submission admits.
type Admission struct {
	Txid [32]byte
	// Tx is the subject, with its proof when it is a token.
	Tx *transaction.Transaction
	// Outputs are the output indices admitted: a token's output, and a
	// root token's anchor and recovery anchor; a carrier's one output.
	Outputs []uint32
	// Retain are the held inputs, sorted: a host keeps every token it
	// admitted, spent or not, voided or not.
	Retain []uint32

	// Token and Kind are set for a token; Read are the transactions its
	// rule read (parent, anchor transaction, chain tree), each proven.
	Token *borgrec.TokenOutput
	Kind  TokenKind
	Read  []*transaction.Transaction

	// Carrier is set for a carrier; Pred is a group record's predecessor.
	Carrier *borgrec.Carrier
	Pred    *borgrec.Carrier
}

// Admit applies the admission rules of docs/host.md to one submission: the
// BEEF as it arrived, and held, the indices of its subject's inputs that
// spend an output the topic holds. held decides only what is retained.
// Every refusal is an error, so a topic manager raises it and the engine
// records nothing for the txid.
func Admit(ctx context.Context, raw []byte, held []uint32, h Host) (*Admission, error) {
	if borgrec.CheckHall(h.Hall) != nil {
		return nil, fmt.Errorf("%w: hall %q", ErrHost, h.Hall)
	}
	bound := h.MaxBEEF
	if bound == 0 {
		bound = chaintoken.DefaultMaxBEEF
	}
	w, err := chaintoken.ReadWire(raw, bound)
	if err != nil {
		return nil, err
	}
	tx := w.SubjectTx()
	if tx == nil {
		return nil, fmt.Errorf("%w: no subject", ErrBEEF)
	}
	a := &Admission{Txid: borgrec.Txid(tx), Tx: tx}
	seen := map[uint32]bool{}
	for _, i := range held {
		if int(i) >= len(tx.Inputs) {
			return nil, fmt.Errorf("%w: previous coin names input %d of %d", ErrHost, i, len(tx.Inputs))
		}
		if !seen[i] {
			seen[i] = true
			a.Retain = append(a.Retain, i)
		}
	}
	sort.Slice(a.Retain, func(i, j int) bool { return a.Retain[i] < a.Retain[j] })
	if len(tx.Outputs) == 0 || tx.Outputs[0].LockingScript == nil {
		return nil, ErrNotBorg
	}
	switch borgrec.Classify(*tx.Outputs[0].LockingScript) {
	case borgrec.KindToken:
		err = admitToken(ctx, w, tx, h, a)
	case borgrec.KindGrant, borgrec.KindGroup, borgrec.KindPolicy, borgrec.KindWrap, borgrec.KindPage:
		err = admitCarrier(ctx, w, tx, h, a)
	default:
		err = ErrNotBorg
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

func source(in *transaction.TransactionInput) chainhash.Hash {
	if in.SourceTXID == nil {
		return chainhash.Hash{}
	}
	return *in.SourceTXID
}

func entryTx(w *chaintoken.Wire, id chainhash.Hash) *transaction.Transaction {
	if e := w.Entry(id); e != nil {
		return e.Tx
	}
	return nil
}

// admitToken is a token: the record, the hall, the shape of the
// submission, the rule of its kind from bytes, and last the proofs.
func admitToken(ctx context.Context, w *chaintoken.Wire, tx *transaction.Transaction, h Host, a *Admission) error {
	tok, err := borgrec.ReadToken(tx)
	if err != nil {
		return err
	}
	o := tok.Org
	if o.Hall != h.Hall {
		return ErrWrongHall
	}
	var need []chainhash.Hash
	if a.Kind, need, err = TokenNeeds(tx, o); err != nil {
		return err
	}
	want := map[chainhash.Hash]bool{chainhash.Hash(a.Txid): true}
	for _, id := range need {
		want[id] = true
	}
	if err := exact(w, want); err != nil {
		return err
	}
	read := make([]*transaction.Transaction, len(need))
	for i, id := range need {
		read[i] = entryTx(w, id)
	}
	switch a.Kind {
	case TokFirst:
		if _, err = borgrec.CheckFirstTx(tx); err == nil {
			tree, vout := read[0], tx.Inputs[0].SourceTxOutIndex
			if int(vout) >= len(tree.Outputs) || tree.Outputs[vout].LockingScript == nil {
				err = fmt.Errorf("%w: the first token spends no output of the tree given", borgrec.ErrShape)
			} else {
				err = borgrec.CheckChainFunding(tok, *tree.Outputs[vout].LockingScript)
			}
		}
	case TokStep:
		_, err = borgrec.CheckStepTx(read[0], tx)
	case TokRecovery:
		_, err = borgrec.CheckRecoveryTx(read[0], tx)
	default:
		anchorTx := read[0]
		if len(read) == 2 {
			anchorTx = read[1]
		}
		var resume bool
		if _, resume, err = borgrec.CheckRootTx(read[0], anchorTx, tx); err == nil && resume != (a.Kind == TokResume) {
			err = fmt.Errorf("%w: a root token's inputs are a root step's or a resume's", borgrec.ErrShape)
		}
	}
	if err != nil {
		return err
	}
	for _, t := range append([]*transaction.Transaction{tx}, read...) {
		ok, err := chaintoken.MinedCheck(ctx, t, h.Headers)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnmined, err)
		}
		if !ok {
			return ErrUnmined
		}
	}
	a.Token, a.Read = tok, read
	a.Outputs = []uint32{borgrec.VoutToken}
	if o.IsRoot() {
		a.Outputs = append(a.Outputs, borgrec.VoutAnchor)
		if len(o.Recovery) != 0 {
			a.Outputs = append(a.Outputs, borgrec.VoutRecovery)
		}
	}
	return nil
}

// TokenNeeds is the rule a token o in tx is held to, and the transactions
// that rule reads, which its submission carries besides it, each proven
// (docs/host.md, "Admission"): a first token's chain tree; a step's and a
// recovery's parent; a root step's and a resume's parent and, when it is
// another transaction, the anchor's.
func TokenNeeds(tx *transaction.Transaction, o *borgrec.Org) (TokenKind, []chainhash.Hash, error) {
	if len(tx.Inputs) == 0 {
		return "", nil, fmt.Errorf("%w: a token spends", borgrec.ErrShape)
	}
	prev := chainhash.Hash(o.Prev)
	switch {
	case o.Seq == 0:
		return TokFirst, []chainhash.Hash{source(tx.Inputs[0])}, nil
	case o.IsRecovery():
		return TokRecovery, []chainhash.Hash{prev}, nil
	case o.IsRoot():
		kind, anchorIn := TokResume, 0
		if source(tx.Inputs[0]) == prev && tx.Inputs[0].SourceTxOutIndex == borgrec.VoutToken {
			kind, anchorIn = TokRootStep, 1
		}
		if anchorIn >= len(tx.Inputs) {
			return "", nil, fmt.Errorf("%w: a root step spends an anchor", borgrec.ErrShape)
		}
		need := []chainhash.Hash{prev}
		if anchor := source(tx.Inputs[anchorIn]); anchor != prev {
			need = append(need, anchor)
		}
		return kind, need, nil
	}
	return TokStep, []chainhash.Hash{prev}, nil
}

// admitCarrier is a carrier: the shape of the submission, borgrec's
// carrier rules, the hall, a group record's transition from its
// predecessor, and last the funding trees' proofs.
func admitCarrier(ctx context.Context, w *chaintoken.Wire, tx *transaction.Transaction, h Host, a *Admission) error {
	if len(tx.Inputs) != 1 {
		return fmt.Errorf("%w: a carrier has one input and one output", borgrec.ErrShape)
	}
	treeID := source(tx.Inputs[0])
	want := map[chainhash.Hash]bool{chainhash.Hash(a.Txid): false, treeID: true}
	// A group record past gseq 0 brings its predecessor and that one's
	// tree. Which record it claims is read before the shape is held, from
	// the predecessor the submission names; the carrier rules then decide.
	var predID, predTreeID chainhash.Hash
	if pre, err := peekGroup(tx); err == nil && pre != nil && pre.Seq > 0 {
		predID = chainhash.Hash(pre.Prev)
		pt := entryTx(w, predID)
		if pt == nil || len(pt.Inputs) != 1 {
			return fmt.Errorf("%w: a group record past gseq 0 is submitted with its predecessor's carrier", ErrBEEF)
		}
		predTreeID = source(pt.Inputs[0])
		want[predID], want[predTreeID] = false, true
	}
	if err := exact(w, want); err != nil {
		return err
	}
	c, err := borgrec.CheckCarrierTx(tx, entryTx(w, treeID))
	if err != nil {
		return err
	}
	if c.Head.Hall != h.Hall {
		return ErrWrongHall
	}
	var pred *borgrec.Carrier
	if c.Kind == borgrec.KindGroup && c.Group.Seq > 0 {
		if pred, err = borgrec.CheckCarrierTx(entryTx(w, predID), entryTx(w, predTreeID)); err != nil {
			return err
		}
		if pred.Kind != borgrec.KindGroup {
			return fmt.Errorf("%w: the predecessor is no group record", borgrec.ErrStep)
		}
		if err := borgrec.CheckGroupTransition(pred.Group, pred.Commitment, c.Group); err != nil {
			return err
		}
	}
	trees := []*transaction.Transaction{entryTx(w, treeID)}
	if pred != nil && predTreeID != treeID {
		trees = append(trees, entryTx(w, predTreeID))
	}
	for _, t := range trees {
		ok, err := chaintoken.MinedCheck(ctx, t, h.Headers)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnmined, err)
		}
		if !ok {
			return ErrUnmined
		}
	}
	a.Carrier, a.Pred, a.Outputs = c, pred, []uint32{0}
	return nil
}

// peekGroup decodes the subject's record when it claims to be a group
// record, so admission knows which predecessor the submission must carry.
// It decides nothing: CheckCarrierTx reads the record again.
func peekGroup(tx *transaction.Transaction) (*borgrec.Group, error) {
	if len(tx.Outputs) != 1 || tx.Outputs[0].LockingScript == nil || borgrec.Classify(*tx.Outputs[0].LockingScript) != borgrec.KindGroup {
		return nil, nil
	}
	rec, ok := pushdrop.FirstPush(*tx.Outputs[0].LockingScript)
	if !ok {
		return nil, nil
	}
	return borgrec.DecodeGroup(rec)
}
