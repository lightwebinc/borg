package module

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/overlay/lookup"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/chaintoken"
	bmodule "github.com/lightwebinc/bcommon/module"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/internal/vectors2"
)

// fakeHost records metrics and logs.
type fakeHost struct {
	mu       sync.Mutex
	counters map[string]float64
	logs     []string
}

func newFakeHost() *fakeHost { return &fakeHost{counters: map[string]float64{}} }

func key(name string, labels map[string]string) string {
	b, _ := json.Marshal(labels)
	return name + string(b)
}

func (h *fakeHost) Log(msg string, _ map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, msg)
}
func (h *fakeHost) Metrics() bmodule.Metrics { return h }
func (h *fakeHost) Inc(name string, labels map[string]string, by float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.counters[key(name, labels)] += by
}
func (h *fakeHost) Preset(name string, labels map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.counters[key(name, labels)]; !ok {
		h.counters[key(name, labels)] = 0
	}
}
func (h *fakeHost) Gauge(string, func() float64) {}
func (h *fakeHost) count(name string, labels map[string]string) float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.counters[key(name, labels)]
}

// store is an engine's storage in memory: outputs by outpoint with the
// Atomic BEEF of their transaction, and the txids applied.
type store struct {
	mu      sync.Mutex
	outs    map[transaction.Outpoint]*bmodule.Output
	applied map[chainhash.Hash]bool
	deleted int
}

func newStore() *store {
	return &store{outs: map[transaction.Outpoint]*bmodule.Output{}, applied: map[chainhash.Hash]bool{}}
}

func (s *store) FindOutput(_ context.Context, o *transaction.Outpoint, _ string) (*bmodule.Output, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outs[*o], nil
}

func (s *store) DeleteOutput(_ context.Context, o *transaction.Outpoint, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.outs[*o]; ok {
		s.deleted++
	}
	delete(s.outs, *o)
	return nil
}

// engine is the admission path of an overlay engine over one topic: it
// hands the manager the submission's bytes, records nothing for a raised
// refusal, and stores what is admitted and tells the lookup service.
type engine struct {
	t     *testing.T
	m     *Mounted
	st    *store
	topic string
	host  *fakeHost
}

const topic = borgrec.TopicPrefix + vectors2.Hall

func newEngine(t *testing.T, hd *vectors2.Blocks, journal Journal, clock func() time.Time) *engine {
	t.Helper()
	host := newFakeHost()
	c := &Config{Halls: []string{vectors2.Hall}, StateDir: t.TempDir(), RetentionDays: FloorDays, MaxBEEF: chaintoken.DefaultMaxBEEF}
	if journal == nil {
		journal = &MemoryJournal{}
	}
	m, err := Mount(host, c, []string{topic}, journal, hd, clock)
	if err != nil {
		t.Fatal(err)
	}
	e := &engine{t: t, m: m, st: newStore(), topic: topic, host: host}
	if _, err := m.LS.Restore(context.Background(), nil, e.st); err != nil {
		t.Fatal(err)
	}
	return e
}

// submit is one submission; the error is the manager's refusal.
func (e *engine) submit(raw []byte) error {
	e.t.Helper()
	ctx := context.Background()
	w, err := chaintoken.ReadWire(raw, chaintoken.DefaultMaxBEEF)
	if err != nil {
		return err
	}
	tx := w.SubjectTx()
	id := chainhash.Hash(*tx.TxID())
	e.st.mu.Lock()
	applied := e.st.applied[id]
	e.st.mu.Unlock()
	if applied {
		return nil
	}
	tm := e.m.Module.Topics[e.topic]
	ai, err := tm.IdentifyAdmissibleOutputs(bmodule.WithSubmission(ctx, raw), nil, &id, nil)
	if err != nil {
		return err
	}
	atomic, err := tx.AtomicBEEF(false)
	if err != nil {
		e.t.Fatal(err)
	}
	e.st.mu.Lock()
	e.st.applied[id] = true
	for _, vout := range ai.OutputsToAdmit {
		op := transaction.Outpoint{Txid: id, Index: vout}
		e.st.outs[op] = &bmodule.Output{Outpoint: op, Topic: e.topic, Beef: atomic}
	}
	e.st.mu.Unlock()
	for _, vout := range ai.OutputsToAdmit {
		if err := e.m.LS.OutputAdmittedByTopic(ctx, &bmodule.OutputAdmittedByTopic{Mode: bmodule.AdmitWholeTx,
			Outpoint: transaction.Outpoint{Txid: id, Index: vout}, Topic: e.topic, AtomicBEEF: atomic}); err != nil {
			e.t.Fatal(err)
		}
	}
	return nil
}

// ask is the engine's lookup route: a refusal wraps ErrRefused, as a
// peer's answer does.
func (e *engine) ask(ctx context.Context, q *lookup.LookupQuestion) (*lookup.LookupAnswer, error) {
	a, err := e.m.LS.Lookup(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", bmodule.ErrRefused, err)
	}
	return a, nil
}

func (e *engine) lookup(t *testing.T, q map[string]any) *lookup.LookupAnswer {
	t.Helper()
	b, _ := json.Marshal(q)
	a, err := e.m.LS.Lookup(context.Background(), &lookup.LookupQuestion{Service: borgrec.LookupService, Query: b})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func refusal(err error) (string, bool) {
	var r *Refused
	if errors.As(err, &r) {
		return r.Reason, r.NotYet
	}
	return "", false
}
