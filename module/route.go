package module

import (
	"context"
	"strconv"
	"strings"

	"github.com/lightwebinc/bcommon/termsroute"

	"github.com/lightwebinc/borg/index"
)

// byteArray writes bytes as a JSON array of numbers, as the TypeScript
// route writes a number[].
type byteArray []byte

func (b byteArray) MarshalJSON() ([]byte, error) {
	var sb strings.Builder
	sb.WriteByte('[')
	for i, c := range b {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.Itoa(int(c)))
	}
	sb.WriteByte(']')
	return []byte(sb.String()), nil
}

// OutputJSON is one output of the route's answer.
type OutputJSON struct {
	Beef        byteArray `json:"beef"`
	OutputIndex uint32    `json:"outputIndex"`
	Context     byteArray `json:"context,omitempty"`
}

// OutputList is an output-list answer as JSON.
type OutputList struct {
	Type    string       `json:"type"`
	Outputs []OutputJSON `json:"outputs"`
}

// Freeform is a freeform answer as JSON.
type Freeform struct {
	Type   string `json:"type"`
	Result any    `json:"result"`
}

// RouteAnswerer is ls_borg as the terms route asks its questions.
type RouteAnswerer struct{ LS *Service }

var _ termsroute.Answerer = RouteAnswerer{}

// Restored implements termsroute.Answerer.
func (r RouteAnswerer) Restored() bool { return r.LS.Restored() }

// Classify implements termsroute.Answerer.
func (r RouteAnswerer) Classify(_ context.Context, q termsroute.Question) (string, error) {
	p, err := index.ParseQuestion(q.Query)
	if err != nil {
		return "", err
	}
	return p.Class, nil
}

// Answer implements termsroute.Answerer.
func (r RouteAnswerer) Answer(ctx context.Context, q termsroute.Question) (any, error) {
	a, err := r.LS.ask(ctx, q.Service, q.Query)
	if err != nil {
		return nil, err
	}
	if a.Outputs == nil {
		return Freeform{Type: "freeform", Result: a.Result}, nil
	}
	outs, err := r.LS.hydrate(ctx, a.Outputs)
	if err != nil {
		return nil, err
	}
	list := OutputList{Type: "output-list", Outputs: make([]OutputJSON, 0, len(outs))}
	for _, o := range outs {
		list.Outputs = append(list.Outputs, OutputJSON{Beef: o.Beef, OutputIndex: o.OutputIndex, Context: o.Context})
	}
	return list, nil
}
