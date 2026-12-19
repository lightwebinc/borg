package module

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/overlay"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/chaintracker"

	bmodule "github.com/lightwebinc/bcommon/module"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
)

// Reasons are every label a host counts a refused submission by.
var Reasons = index.Reasons

// AdmitKinds are what an admitted transaction was: a token by its rule, or
// a carrier by its record.
var AdmitKinds = []string{
	string(index.TokFirst), string(index.TokStep), string(index.TokRootStep), string(index.TokResume), string(index.TokRecovery),
	string(borgrec.KindGrant), string(borgrec.KindGroup), string(borgrec.KindPolicy), string(borgrec.KindWrap), string(borgrec.KindPage),
}

// RecentAdmissions is how many admitted txids a manager remembers to count
// each once.
const RecentAdmissions = 4096

// Refused is raised for every refusal, so the engine stores nothing and
// marks nothing spent (bcommon module.Refused). A host answers a final one
// as a refusal of the object and catch-up does not ask again; one that is
// not yet (NotYet: unmined, cap) is answered as "send it again".
type Refused = bmodule.Refused

// ErrNoSubmission is a host that hands the manager a parsed BEEF without
// the submission's bytes (bcommon module.WithSubmission): admission
// decides on the wire form, which a parsed and merged BEEF no longer shows.
var ErrNoSubmission = errors.New("borg: the host did not hand the manager the submission's bytes (bcommon module.WithSubmission)")

// TopicManager is tm_borg_<name>_<suffix>: the topic manager of one hall.
// The rules are index.Admit's, and the cap the index's; this is the engine
// seam.
//
// The engine records every transaction a topic manager returns
// instructions for as applied, empty instructions included, and never
// shows that txid to a manager again. A refusal returned as empty
// instructions would therefore be permanent for the txid: anyone could
// suppress a genuine object by submitting a malformed BEEF of it first,
// and a token refused while the host's headers lagged would stay refused.
// So every refusal is raised, and the engine records nothing.
type TopicManager struct {
	Topic string
	Hall  string
	host  bmodule.Host
	h     index.Host
	ix    *index.Index

	mu     sync.Mutex
	recent map[chainhash.Hash]bool
	order  []chainhash.Hash
}

var _ bmodule.TopicManager = (*TopicManager)(nil)

// NewTopicManager makes the manager of one topic over the index ix.
func NewTopicManager(topic string, host bmodule.Host, headers chaintracker.ChainTracker, maxBEEF int, ix *index.Index) (*TopicManager, error) {
	if !strings.HasPrefix(topic, borgrec.TopicPrefix) {
		return nil, fmt.Errorf("borg: %s is not a tm_borg_ topic", topic)
	}
	hall := topic[len(borgrec.TopicPrefix):]
	if err := borgrec.CheckHall(hall); err != nil {
		return nil, err
	}
	return &TopicManager{Topic: topic, Hall: hall, host: host, ix: ix, h: index.Host{Hall: hall, Headers: headers, MaxBEEF: maxBEEF},
		recent: map[chainhash.Hash]bool{}}, nil
}

// Admit applies the rules to the submission's bytes with the held inputs.
func (t *TopicManager) Admit(ctx context.Context, raw []byte, held []uint32) (overlay.AdmittanceInstructions, error) {
	a, err := index.Admit(ctx, raw, held, t.h)
	if err == nil && a.Carrier != nil {
		_, err = t.ix.Gate(a.Carrier)
	}
	if err != nil {
		reason := index.Reason(err)
		if reason == "other" {
			return overlay.AdmittanceInstructions{}, err
		}
		t.host.Metrics().Inc("borg_refused_total", map[string]string{"reason": reason}, 1)
		t.host.Log("tm_borg refused", map[string]any{"topic": t.Topic, "reason": reason, "detail": err.Error()})
		return overlay.AdmittanceInstructions{}, &Refused{App: "borg", Reason: reason, Detail: err.Error(), NotYet: index.NotYet[reason]}
	}
	kind := string(a.Kind)
	if a.Carrier != nil {
		kind = string(a.Carrier.Kind)
	}
	t.count(kind, chainhash.Hash(a.Txid))
	return overlay.AdmittanceInstructions{OutputsToAdmit: a.Outputs, CoinsToRetain: a.Retain}, nil
}

// IdentifyAdmissibleOutputs implements bcommon's module.TopicManager over
// the submission's bytes in ctx.
func (t *TopicManager) IdentifyAdmissibleOutputs(ctx context.Context, _ *transaction.Beef, _ *chainhash.Hash, previousCoins []uint32) (overlay.AdmittanceInstructions, error) {
	raw, ok := bmodule.Submission(ctx)
	if !ok {
		return overlay.AdmittanceInstructions{}, ErrNoSubmission
	}
	return t.Admit(ctx, raw, previousCoins)
}

// count counts an admission once per transaction: borg_admitted_total
// counts distinct transactions, borg_admitted_repeats_total the rest.
func (t *TopicManager) count(kind string, txid chainhash.Hash) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.recent[txid] {
		t.host.Metrics().Inc("borg_admitted_repeats_total", map[string]string{"kind": kind}, 1)
		return
	}
	t.recent[txid] = true
	t.order = append(t.order, txid)
	if len(t.order) > RecentAdmissions {
		delete(t.recent, t.order[0])
		t.order = t.order[1:]
	}
	t.host.Metrics().Inc("borg_admitted_total", map[string]string{"kind": kind}, 1)
}

// GetDocumentation implements module.TopicManager.
func (t *TopicManager) GetDocumentation() string {
	return strings.Join([]string{
		"# " + t.Topic,
		"",
		"The borg hall " + t.Hall + " (version 2): mined tokens of each organization's one",
		"chain, each submitted with the transactions its rule reads (its parent; a root",
		"token's anchor transaction; a first token's chain tree), and unmined carriers,",
		"each with its funding tree (and a group record past gseq 0 with its predecessor).",
		"Each is admitted on its own bytes and the host's headers. Every refusal is raised,",
		"so nothing refused is recorded.",
	}, "\n")
}

// GetMetaData implements module.TopicManager.
func (t *TopicManager) GetMetaData() *overlay.MetaData {
	return &overlay.MetaData{Name: t.Topic, Description: "Admits the borg hall " + t.Hall + "."}
}
