package borgtest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
)

// HTTPHost serves a World over HTTP as a borg version 2 host does: POST
// /lookup with {"service": "ls_borg", "query": ...}, answered by borg's own
// index (the host's admission index and question classes), each output
// hydrated with its Atomic BEEF and its context. It holds what the World's
// hosts hold, as of the last Sync. An application's tests point a
// hostclient at URL, or several HTTPHosts at one World for plurality.
type HTTPHost struct {
	W   *World
	URL string
	// Refused are the carriers the last Sync's index did not take.
	Refused []error

	mu  sync.Mutex
	ix  *index.Index
	srv *httptest.Server
}

// NewHTTPHost starts a host over w and syncs it. Close stops it.
func NewHTTPHost(w *World) *HTTPHost {
	h := &HTTPHost{W: w}
	h.Sync()
	h.srv = httptest.NewServer(h)
	h.URL = h.srv.URL
	return h
}

// Close stops the server.
func (h *HTTPHost) Close() { h.srv.Close() }

// Sync rebuilds the index from what the World's hosts hold now: call it
// after minting or publishing.
func (h *HTTPHost) Sync() {
	ix := index.New(index.Options{Headers: h.W.Headers()})
	h.Refused = nil
	mined, carriers := h.W.Held()
	at := time.Now()
	for _, tx := range mined {
		ix.AddToken(tx, at)
	}
	for _, tx := range carriers {
		c, err := index.ReadCarrier(tx)
		if err == nil {
			_, err = ix.AddCarrier(tx, c, at)
		}
		if err != nil {
			h.Refused = append(h.Refused, err)
		}
	}
	h.mu.Lock()
	h.ix = ix
	h.mu.Unlock()
}

type answerOutput struct {
	Beef        []byte `json:"beef"`
	OutputIndex uint32 `json:"outputIndex"`
	Context     []byte `json:"context,omitempty"`
}

// ServeHTTP answers POST /lookup; anything else is 404.
func (h *HTTPHost) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/lookup" {
		http.NotFound(rw, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	var q struct {
		Service string          `json:"service"`
		Query   json.RawMessage `json:"query"`
	}
	if err := json.Unmarshal(body, &q); err != nil || q.Service != borgrec.LookupService {
		http.Error(rw, "not an ls_borg question", http.StatusBadRequest)
		return
	}
	out, err := h.answer(r.Context(), q.Query)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(out)
}

func (h *HTTPHost) answer(ctx context.Context, query []byte) (any, error) {
	p, err := index.ParseQuestion(query)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	ix := h.ix
	h.mu.Unlock()
	a, err := ix.Answer(ctx, p)
	if err != nil {
		return nil, err
	}
	if a.Outputs == nil {
		return map[string]any{"type": "freeform", "result": a.Result}, nil
	}
	outs := make([]answerOutput, 0, len(a.Outputs))
	for _, o := range a.Outputs {
		tx, ok := ix.Tx(o.Txid)
		if !ok {
			continue
		}
		beef, err := beefOf(tx)
		if err != nil {
			return nil, err
		}
		c, err := json.Marshal(o.Context)
		if err != nil {
			return nil, err
		}
		outs = append(outs, answerOutput{Beef: beef, OutputIndex: o.Vout, Context: c})
	}
	return map[string]any{"type": "output-list", "outputs": outs}, nil
}

// beefOf is the BEEF a host answers for tx. A mined token goes whole with
// its proof. A carrier goes after its funding tree; the World's trees spend
// made-up coins and are never mined, so the tree goes as a copy that ends
// its line with a stand-in proof, a single-transaction block. The reader
// takes the tree for its outputs and keys, never for its proof.
func beefOf(tx *transaction.Transaction) ([]byte, error) {
	if tx == nil {
		return nil, errors.New("borgtest: no transaction")
	}
	if tx.MerklePath != nil || len(tx.Inputs) != 1 || tx.Inputs[0].SourceTransaction == nil {
		return index.SubmissionBEEF(tx)
	}
	tree, err := transaction.NewTransactionFromBytes(tx.Inputs[0].SourceTransaction.Bytes())
	if err != nil {
		return nil, err
	}
	h := *tree.TxID()
	yes := true
	tree.MerklePath = transaction.NewMerklePath(1, [][]*transaction.PathElement{{{Offset: 0, Hash: &h, Txid: &yes}}})
	c, err := transaction.NewTransactionFromBytes(tx.Bytes())
	if err != nil {
		return nil, err
	}
	c.Inputs[0].SourceTransaction = tree
	return index.SubmissionBEEF(tree, c)
}
