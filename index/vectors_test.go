package index_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
	"github.com/lightwebinc/borg/internal/vectors2"
)

type vcase struct {
	Name   string            `json:"name"`
	Hex    map[string]string `json:"hex"`
	Input  map[string]any    `json:"input"`
	Expect map[string]any    `json:"expect"`
}

func load(t *testing.T, name string) []vcase {
	t.Helper()
	b, err := os.ReadFile("../testdata/vectors/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []vcase `json:"cases"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatalf("%s: no cases", name)
	}
	return f.Cases
}

// rawQueries reads each question as its bytes in the file: decoding it
// into a map and back would merge a field given twice.
func rawQueries(t *testing.T) map[string][]byte {
	t.Helper()
	b, err := os.ReadFile("../testdata/vectors/query-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []struct {
			Name  string `json:"name"`
			Input struct {
				Query json.RawMessage `json:"query"`
			} `json:"input"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, c := range f.Cases {
		out[c.Name] = c.Input.Query
	}
	return out
}

func plain(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func roots(t *testing.T) map[string]string {
	t.Helper()
	in := load(t, "index-v2")[0].Input["roots"].(map[string]any)
	out := map[string]string{}
	for k, v := range in {
		out[k] = v.(string)
	}
	return out
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestRefusalVectors judges every refusal-v2 submission from the file's
// bytes alone.
func TestRefusalVectors(t *testing.T) {
	r := roots(t)
	for _, c := range load(t, "refusal-v2") {
		hd, err := vectors2.HeadersOf(r, uint32(c.Input["tip"].(float64)))
		if err != nil {
			t.Fatal(err)
		}
		a, err := index.Admit(context.Background(), unhex(t, c.Hex["beef"]), nil, index.Host{Hall: c.Input["hall"].(string), Headers: hd})
		got := "ok"
		if err != nil {
			got = index.Reason(err)
		}
		if got != c.Expect["verdict"] {
			t.Errorf("%s: %s (%v), want %v", c.Name, got, err, c.Expect["verdict"])
			continue
		}
		if index.NotYet[got] != c.Expect["notYet"] {
			t.Errorf("%s: notYet", c.Name)
		}
		if a == nil {
			continue
		}
		if hex.EncodeToString(a.Txid[:]) != c.Expect["txid"] || !reflect.DeepEqual(plain(a.Outputs), c.Expect["outputs"]) {
			t.Errorf("%s: txid or outputs", c.Name)
		}
	}
}

// TestIndexAndQueryVectors feeds one host the index-v2 submissions in
// order, compares every view, then asks every query-v2 question.
func TestIndexAndQueryVectors(t *testing.T) {
	ctx := context.Background()
	hd, err := vectors2.HeadersOf(roots(t), vectors2.HostTip)
	if err != nil {
		t.Fatal(err)
	}
	ix := index.New(index.Options{Headers: hd, Now: func() time.Time { return time.Unix(vectors2.Created, 0) }})
	var lines []index.Line
	for _, c := range load(t, "index-v2") {
		hd.TipAt = uint32(c.Input["tip"].(float64))
		if b := c.Hex["beef"]; b != "" {
			a, _, err := ix.Submit(ctx, unhex(t, b), nil, index.Host{Hall: vectors2.Hall, Headers: hd})
			if err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			if a.Token != nil {
				lines = append(lines, index.TokenLine(a.Tx, time.Unix(vectors2.Created, 0)))
			} else {
				lines = append(lines, index.CarrierLine(a.Tx, time.Unix(vectors2.Created, 0)))
			}
		}
		for o, want := range c.Expect["views"].(map[string]any) {
			var k index.Org
			k.Hall = vectors2.Hall
			copy(k.Origin[:], unhex(t, o))
			if got := plain(ix.View(ctx, k).Report()); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: view of %s\n got %v\nwant %v", c.Name, o[:8], got, want)
			}
		}
	}
	queries := func(ix *index.Index, what string) {
		raws := rawQueries(t)
		for _, c := range load(t, "query-v2") {
			raw := raws[c.Name]
			p, err := index.ParseQuestion(raw)
			got := "ok"
			if err != nil {
				got = "question"
			}
			if got != c.Expect["verdict"] {
				t.Errorf("%s %s: %s (%v)", what, c.Name, got, err)
				continue
			}
			if err != nil {
				continue
			}
			a, err := ix.Answer(ctx, p)
			if err != nil {
				t.Fatalf("%s %s: %v", what, c.Name, err)
			}
			if got := plain(vectors2.AnswerJSON(a)); !reflect.DeepEqual(got, c.Expect["answer"]) {
				t.Errorf("%s %s:\n got %v\nwant %v", what, c.Name, got, c.Expect["answer"])
			}
		}
	}
	hd.TipAt = vectors2.HostTip
	queries(ix, "live")

	// A host restarted from its journal answers the same, voided tokens
	// and the unresolved resume included.
	again := index.New(index.Options{Headers: hd, Now: func() time.Time { return time.Unix(vectors2.Created, 0) }})
	for _, l := range lines {
		b, err := l.Encode()
		if err != nil {
			t.Fatal(err)
		}
		back, err := index.DecodeLine(b)
		if err != nil {
			t.Fatal(err)
		}
		if err := again.Apply(back); err != nil {
			t.Fatal(err)
		}
	}
	queries(again, "restored")
	for _, k := range ix.Orgs(vectors2.Hall) {
		if !reflect.DeepEqual(plain(ix.View(ctx, k).Report()), plain(again.View(ctx, k).Report())) {
			t.Errorf("restored view of %x differs", k.Origin[:4])
		}
	}
	if ix.Counts() != again.Counts() {
		t.Errorf("counts %+v, restored %+v", ix.Counts(), again.Counts())
	}
	_ = borgrec.OriginLen
}
