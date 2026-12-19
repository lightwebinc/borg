package module

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	"github.com/bsv-blockchain/go-sdk/overlay"
	"github.com/bsv-blockchain/go-sdk/overlay/lookup"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/chaintracker"

	"github.com/lightwebinc/bcommon/chaintoken"
	bmodule "github.com/lightwebinc/bcommon/module"
	"github.com/lightwebinc/bcommon/replay"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
)

// Deleter is a storage that can delete an output: what retention and the
// cap need beyond the contract's RestoreStorage. A host whose storage
// cannot delete keeps what the index dropped, unanswered.
type Deleter interface {
	DeleteOutput(ctx context.Context, outpoint *transaction.Outpoint, topic string) error
}

// Options build a Service.
type Options struct {
	// Halls are the hall identifiers the host carries.
	Halls   []string
	Host    bmodule.Host
	Journal Journal
	// RetentionDays is how long a host keeps a committed carrier after it
	// leaves its organization's state, at least FloorDays (31 when zero).
	RetentionDays int
	// Now is the host's clock; time.Now when nil.
	Now func() time.Time
	// Trees is the chain view a replay reads a chain's first token's parent
	// from; nil when the host has none.
	Trees replay.TreeSource
	// Headers are the host's block headers; MaxBEEF the topic managers'
	// bound (chaintoken's default when zero).
	Headers chaintracker.ChainTracker
	MaxBEEF int
}

// Service is ls_borg over the index. Its methods are safe for concurrent
// use.
type Service struct {
	o     Options
	Index *index.Index
	halls map[string]bool
	trees replay.TreeSource

	mu       sync.Mutex
	storage  bmodule.RestoreStorage
	restored bool
}

var _ bmodule.LookupService = (*Service)(nil)
var _ bmodule.Restorer = (*Service)(nil)

// NewService makes the lookup service of the halls configured.
func NewService(o Options) (*Service, error) {
	if len(o.Halls) == 0 || o.Host == nil || o.Journal == nil {
		return nil, errors.New("ls_borg: halls, a host and a journal are required")
	}
	if o.RetentionDays == 0 {
		o.RetentionDays = FloorDays
	}
	if o.RetentionDays < FloorDays {
		return nil, fmt.Errorf("ls_borg: retention of %d days, under the floor of %d", o.RetentionDays, FloorDays)
	}
	if o.MaxBEEF == 0 {
		o.MaxBEEF = chaintoken.DefaultMaxBEEF
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Service{o: o, halls: map[string]bool{}, trees: o.Trees,
		Index: index.New(index.Options{Headers: o.Headers, Now: o.Now, Retain: time.Duration(o.RetentionDays) * 24 * time.Hour})}
	for _, h := range o.Halls {
		s.halls[h] = true
	}
	return s, nil
}

func (s *Service) hallOf(topic string) (string, bool) {
	if !strings.HasPrefix(topic, borgrec.TopicPrefix) {
		return "", false
	}
	h := topic[len(borgrec.TopicPrefix):]
	return h, s.halls[h]
}

// AdmissionMode implements module.LookupService: the whole transaction.
func (*Service) AdmissionMode() bmodule.AdmissionMode { return bmodule.AdmitWholeTx }

// SpendNotificationMode implements module.LookupService: the index learns
// the spends that count from the tokens themselves.
func (*Service) SpendNotificationMode() bmodule.SpendNotificationMode { return bmodule.SpendNone }

// Restored reports whether Restore has run.
func (s *Service) Restored() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restored
}

// write appends a journal line and counts it. A journal that cannot be
// written is an error of the admission: the engine retries it, and the
// index holds nothing it could not rebuild.
func (s *Service) write(l index.Line) error {
	if err := s.o.Journal.Append(l); err != nil {
		return err
	}
	s.o.Host.Metrics().Inc("borg_journal_lines_total", nil, 1)
	return nil
}

// OutputAdmittedByTopic implements module.LookupService: the index takes
// the token or the carrier the engine stored. A token is indexed once,
// whichever of its outputs arrives first.
func (s *Service) OutputAdmittedByTopic(ctx context.Context, p *bmodule.OutputAdmittedByTopic) error {
	hall, ok := s.hallOf(p.Topic)
	if !ok {
		return nil
	}
	tx, err := chaintoken.Stored(p.AtomicBEEF, s.o.MaxBEEF)
	if err != nil {
		return err
	}
	return s.take(ctx, hall, tx, true)
}

// take indexes and journals one stored transaction; journal false when it
// came from the journal.
func (s *Service) take(ctx context.Context, hall string, tx *transaction.Transaction, journal bool) error {
	if len(tx.Outputs) == 0 || tx.Outputs[0].LockingScript == nil {
		return nil
	}
	id := borgrec.Txid(tx)
	now := s.o.Now()
	if borgrec.Classify(*tx.Outputs[0].LockingScript) == borgrec.KindToken {
		if s.Index.HasToken(id) {
			return nil
		}
		if journal {
			if err := s.write(index.TokenLine(tx, now)); err != nil {
				return err
			}
		}
		s.Index.AddToken(tx, now)
		return nil
	}
	if s.Index.HasCarrier(id) {
		return nil
	}
	c, err := index.ReadCarrier(tx)
	if err != nil {
		return err
	}
	if c.Head.Hall != hall {
		return nil
	}
	evicted, err := s.Index.AddCarrier(tx, c, now)
	if errors.Is(err, index.ErrCap) {
		// Another carrier of the outpoint got in between the manager's
		// gate and here: this one is past the cap, and leaves storage.
		s.delete(ctx, hall, id, "cap")
		return nil
	}
	if err != nil {
		return err
	}
	if journal {
		if err := s.write(index.CarrierLine(tx, now)); err != nil {
			s.Index.Drop(id)
			return err
		}
	}
	if evicted != ([32]byte{}) {
		if err := s.write(index.DropLine(evicted, now)); err != nil {
			return err
		}
		s.delete(ctx, hall, evicted, "cap")
	}
	return nil
}

// delete removes a dropped carrier's output from the host's storage, when
// the storage can delete.
func (s *Service) delete(ctx context.Context, hall string, id [32]byte, why string) {
	s.o.Host.Metrics().Inc("borg_dropped_total", map[string]string{"why": why}, 1)
	s.mu.Lock()
	st := s.storage
	s.mu.Unlock()
	if d, ok := st.(Deleter); ok {
		if err := d.DeleteOutput(ctx, &transaction.Outpoint{Txid: chainhash.Hash(id), Index: 0}, borgrec.Topic(hall)); err != nil {
			s.o.Host.Log("ls_borg could not delete a dropped carrier", map[string]any{"txid": chainhash.Hash(id).String(), "err": err.Error()})
		}
	}
}

// ErrCommitted refuses the eviction of a carrier a held token commits.
var ErrCommitted = errors.New("ls_borg: the carrier is committed and kept (spec section 9.3)")

// OutputEvicted implements module.LookupService: an evicted uncommitted
// carrier is dropped and never answered again; the eviction of a committed
// one is refused (ErrCommitted). A token is never evicted by borg; one
// the host evicts is logged and kept, since a resume or a recovery may
// name it as its base.
func (s *Service) OutputEvicted(_ context.Context, o *transaction.Outpoint) error {
	id := [32]byte(o.Txid)
	if s.Index.Committed(id) {
		// Spec section 9.3: a committed carrier is kept while committed.
		// The eviction is refused, and the index and journal keep it.
		return fmt.Errorf("%w: %s", ErrCommitted, o.Txid.String())
	}
	if s.Index.HasCarrier(id) {
		if err := s.write(index.DropLine(id, s.o.Now())); err != nil {
			return err
		}
		s.Index.Drop(id)
		return nil
	}
	if s.Index.HasToken(id) {
		s.o.Host.Log("ls_borg: the host evicted a token; the index keeps it", map[string]any{"txid": o.Txid.String()})
	}
	return nil
}

// Prune applies retention and deletes what it dropped from storage.
func (s *Service) Prune(ctx context.Context) {
	for _, id := range s.Index.Prune(ctx) {
		if err := s.write(index.DropLine(id, s.o.Now())); err != nil {
			s.o.Host.Log("ls_borg could not journal a drop", map[string]any{"err": err.Error()})
		}
		for h := range s.halls {
			s.delete(ctx, h, id, "retention")
		}
	}
}

// Restore implements module.Restorer: the index from the journal, then
// every output of this module's topics the host hands over that the
// journal lacks (written to the journal as it is indexed). An admission
// that arrives meanwhile is indexed too; the index takes each object once.
func (s *Service) Restore(ctx context.Context, outputs []bmodule.Output, storage bmodule.RestoreStorage) (int, error) {
	lines, err := s.o.Journal.Load()
	if err != nil {
		return 0, err
	}
	for _, l := range lines {
		if err := s.Index.Apply(l); err != nil {
			return 0, err
		}
	}
	n := len(lines)
	for _, o := range outputs {
		hall, ok := s.hallOf(o.Topic)
		if !ok || o.Outpoint.Index != 0 {
			continue
		}
		beef := o.Beef
		if beef == nil && storage != nil {
			full, err := storage.FindOutput(ctx, &o.Outpoint, o.Topic)
			if err != nil {
				return n, err
			}
			if full != nil {
				beef = full.Beef
			}
		}
		if beef == nil {
			continue
		}
		tx, err := chaintoken.Stored(beef, s.o.MaxBEEF)
		if err != nil {
			continue
		}
		if err := s.take(ctx, hall, tx, true); err != nil {
			return n, err
		}
		n++
	}
	s.Index.Restarted()
	s.mu.Lock()
	s.storage, s.restored = storage, true
	s.mu.Unlock()
	return n, nil
}

// Lookup implements module.LookupService: an output list hydrated from the
// host's storage, each output with its context, or a freeform result.
func (s *Service) Lookup(ctx context.Context, q *lookup.LookupQuestion) (*lookup.LookupAnswer, error) {
	a, err := s.ask(ctx, q.Service, q.Query)
	if err != nil {
		return nil, err
	}
	if a.Outputs == nil {
		return &lookup.LookupAnswer{Type: lookup.AnswerTypeFreeform, Result: a.Result}, nil
	}
	outs, err := s.hydrate(ctx, a.Outputs)
	if err != nil {
		return nil, err
	}
	ans := &lookup.LookupAnswer{Type: lookup.AnswerTypeOutputList, Outputs: make([]*lookup.OutputListItem, 0, len(outs)), Result: outs}
	for _, o := range outs {
		ans.Outputs = append(ans.Outputs, &lookup.OutputListItem{Beef: o.Beef, OutputIndex: o.OutputIndex})
	}
	return ans, nil
}

func (s *Service) ask(ctx context.Context, service string, query []byte) (*index.Answer, error) {
	if service != borgrec.LookupService {
		return nil, fmt.Errorf("%w: service %q", index.ErrQuestion, service)
	}
	p, err := index.ParseQuestion(query)
	if err != nil {
		return nil, err
	}
	if !s.halls[p.Org.Hall] {
		return nil, fmt.Errorf("%w: this host does not carry hall %s", index.ErrQuestion, p.Org.Hall)
	}
	return s.Index.Answer(ctx, p)
}

// hydrate reads each output's BEEF from the host's storage, as the engine
// hydrates an answer; an output storage no longer has is left out.
func (s *Service) hydrate(ctx context.Context, outs []index.Output) ([]bmodule.HydratedOutput, error) {
	s.mu.Lock()
	storage := s.storage
	s.mu.Unlock()
	if storage == nil {
		return nil, errors.New("ls_borg: storage is not restored yet")
	}
	out := make([]bmodule.HydratedOutput, 0, len(outs))
	for _, o := range outs {
		found, err := storage.FindOutput(ctx, &transaction.Outpoint{Txid: chainhash.Hash(o.Txid), Index: o.Vout}, "")
		if err != nil {
			return nil, err
		}
		if found == nil || found.Beef == nil {
			continue
		}
		c, err := json.Marshal(o.Context)
		if err != nil {
			return nil, err
		}
		out = append(out, bmodule.HydratedOutput{Beef: found.Beef, OutputIndex: o.Vout, Context: c})
	}
	return out, nil
}

// GetDocumentation implements module.LookupService.
func (s *Service) GetDocumentation() string {
	return strings.Join([]string{
		"# " + borgrec.LookupService,
		"",
		"Questions are JSON objects with a `class` and the organization `[hall, origin]`:",
		"`org` (the latest root token and the tip), `path` (the tokens of the canonical path",
		"from a token, `token`, `limit`), `set` (one set's entries after a token, `set`,",
		"`token`, `after`, `limit`), `carrier` (by `commitment`) and `group` (a group's",
		"current records and the wraps they name, by `group`); and `origins` by `[hall, key]`.",
		"Every class is free. See docs/host.md.",
	}, "\n")
}

// GetMetaData implements module.LookupService.
func (s *Service) GetMetaData() *overlay.MetaData {
	return &overlay.MetaData{Name: borgrec.LookupService, Description: "Answers the borg halls this host carries."}
}
