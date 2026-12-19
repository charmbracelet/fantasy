package fantasytest

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"iter"
	"net/http"
	"slices"
	"sync"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// Turn is one scripted reply of a Fake.
type Turn struct {
	// Parts are streamed in order. Each opens with EventPartStart, sends
	// text, reasoning text or tool input as deltas, and closes with
	// EventPartEnd carrying the part.
	//
	// The Fake fills in what a real stream would always have: reasoning
	// and provider parts without a Producer get fantasy.ProducerOf(API,
	// model), tool calls without an ID get "call-<turn>-<part>" (1-based),
	// tool calls without Input get {}, and a call marked Invalid whose
	// Input is not a JSON string gets its raw Input as one. Annotations
	// on a text part get a missing Producer the same way. A part it
	// cannot make valid (no kind, a tool call without a Name or with
	// invalid JSON input, a provider part without a Type or valid Data,
	// annotations on a part that is not text or with no Type or invalid
	// JSON Raw, a foreign Producer) fails the call with ErrInvalidRequest
	// naming the turn and part.
	Parts []fantasy.Part
	// Usage is reported in an EventUsage when it is not zero.
	Usage fantasy.Usage
	// Finish is the reason in EventFinish; zero means FinishToolCalls when
	// Parts hold a tool call and FinishStop otherwise.
	Finish fantasy.FinishReason
	// Err fails the call. With no Parts it is the stream's only item, as
	// when an API rejects a request; otherwise it follows the parts in
	// place of EventFinish. An error that is not a *fantasy.Error is
	// wrapped in one, as transport.NetError does.
	Err error
	// Events, when not nil, are yielded verbatim in place of everything
	// above except Err, which follows them. It scripts streams the Fake
	// would not produce, including ones that break the contract.
	Events []fantasy.Event
}

// Fake is a Model that answers each Stream call with the next of Turns,
// then with Reply, and records the requests it gets. Apart from
// Turn.Events, every stream it returns follows the contract that Check
// verifies, so code under test sees what a well-behaved provider sends.
//
// EventStart reports ID "fake-<call>" and the requested model, or "fake"
// when the request names none; Producers use the same model.
//
// A Fake is safe for concurrent use once its fields are set.
type Fake struct {
	// Turns are the replies to the first calls, in order.
	Turns []Turn
	// Reply, when set, answers the calls after Turns: call n, counting
	// from 0 over all calls, gets Reply(n, req). Without it those calls
	// fail with ErrInvalidRequest.
	Reply func(n int, req *fantasy.Request) Turn
	// API names the wire API in Producers and errors; empty means "fake".
	API string

	mu   sync.Mutex
	reqs []fantasy.Request
}

// Stream records req and plays the next turn.
func (f *Fake) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	api := f.API
	if api == "" {
		api = "fake"
	}
	r := *req
	r.Messages = slices.Clone(req.Messages)
	r.System = slices.Clone(req.System)
	r.Tools = slices.Clone(req.Tools)
	f.mu.Lock()
	n := len(f.reqs)
	f.reqs = append(f.reqs, r)
	f.mu.Unlock()
	var t Turn
	switch {
	case n < len(f.Turns):
		t = f.Turns[n]
	case f.Reply != nil:
		t = f.Reply(n, req)
	default:
		// An error, not a default reply: an unplanned call is a test bug.
		return fail(&fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api,
			Message: fmt.Sprintf("fantasytest: Fake has %d turns and no Reply, got call %d", len(f.Turns), n+1)})
	}
	evs := t.Events
	if evs == nil {
		var err *fantasy.Error
		if evs, err = t.events(api, req.Model, n); err != nil {
			return fail(err)
		}
	}
	return func(yield func(fantasy.Event, error) bool) {
		for _, ev := range evs {
			if err := ctx.Err(); err != nil {
				yield(fantasy.Event{}, transport.NetError(api, err))
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
		if t.Err != nil {
			yield(fantasy.Event{}, transport.NetError(api, t.Err))
		}
	}
}

// Requests returns copies of the requests received so far, in order.
// Each has its own Messages, System and Tools slices; the parts they
// hold are shared with the caller's.
func (f *Fake) Requests() []fantasy.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

func fail(err *fantasy.Error) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) { yield(fantasy.Event{}, err) }
}

// events builds the stream for turn n, or explains which part it cannot
// make valid.
func (t *Turn) events(api, model string, n int) ([]fantasy.Event, *fantasy.Error) {
	if model == "" {
		model = "fake"
	}
	producer := fantasy.ProducerOf(api, model)
	evs := []fantasy.Event{{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: fmt.Sprintf("fake-%d", n+1), Model: model, Header: http.Header{}}}}
	calls := false
	for i, p := range t.Parts {
		bad := func(format string, args ...any) *fantasy.Error {
			return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api,
				Message: fmt.Sprintf("fantasytest: turn %d part %d: ", n+1, i) + fmt.Sprintf(format, args...)}
		}
		ours := func(p string) bool {
			return p == "" || (&fantasy.Reasoning{Producer: p}).From(api, model)
		}
		end := p
		start := fantasy.Part{Kind: p.Kind}
		var kind fantasy.EventKind
		var text string
		switch p.Kind {
		case fantasy.PartText:
			kind, text = fantasy.EventTextDelta, p.Text
		case fantasy.PartReasoning:
			r := fantasy.Reasoning{}
			if p.Reasoning != nil {
				r = *p.Reasoning
			}
			if !ours(r.Producer) {
				return nil, bad("reasoning Producer %q is not %q; script foreign reasoning with Turn.Events", r.Producer, producer)
			}
			if r.Producer == "" {
				r.Producer = producer
			}
			end.Reasoning = &r
			kind, text = fantasy.EventReasoningDelta, r.Text
		case fantasy.PartToolCall:
			calls = true
			if p.ToolCall == nil {
				return nil, bad("tool call part without ToolCall")
			}
			c := *p.ToolCall
			if c.Name == "" {
				return nil, bad("tool call without a Name")
			}
			if c.ID == "" {
				c.ID = fmt.Sprintf("call-%d-%d", n+1, i+1)
			}
			var err error
			if text, err = toolInput(&c); err != nil {
				return nil, bad("%v", err)
			}
			end.ToolCall = &c
			start.ToolCall = &fantasy.ToolCall{ID: c.ID, Name: c.Name}
			kind = fantasy.EventToolInputDelta
		case fantasy.PartProvider:
			if p.Provider == nil || p.Provider.Type == "" || !p.Provider.Data.IsValid() {
				return nil, bad("provider part needs a Type and valid JSON Data")
			}
			if !ours(p.Provider.Producer) {
				return nil, bad("provider Producer %q is not %q", p.Provider.Producer, producer)
			}
			pv := *p.Provider
			if pv.Producer == "" {
				pv.Producer = producer
			}
			end.Provider = &pv
		case fantasy.PartFile, fantasy.PartToolResult:
		default:
			return nil, bad("part kind %v", p.Kind)
		}
		evs = append(evs, fantasy.Event{Kind: fantasy.EventPartStart, Index: i, Part: &start})
		for _, d := range halves(text) {
			evs = append(evs, fantasy.Event{Kind: kind, Index: i, Delta: d})
		}
		if len(p.Annotations) > 0 {
			if p.Kind != fantasy.PartText {
				return nil, bad("only text parts carry annotations")
			}
			end.Annotations = slices.Clone(p.Annotations)
			for j := range end.Annotations {
				a := &end.Annotations[j]
				if a.Producer == "" {
					a.Producer = producer
				}
				if !ours(a.Producer) {
					return nil, bad("annotation %d Producer %q is not %q", j, a.Producer, producer)
				}
				if a.Type == "" || !a.Raw.IsValid() {
					return nil, bad("annotation %d needs a Type and valid JSON Raw", j)
				}
			}
		}
		evs = append(evs, fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: &end})
	}
	if t.Err != nil && len(t.Parts) == 0 {
		return nil, nil
	}
	if t.Usage != (fantasy.Usage{}) {
		u := t.Usage
		evs = append(evs, fantasy.Event{Kind: fantasy.EventUsage, Usage: &u})
	}
	if t.Err == nil {
		fin := t.Finish
		if fin == fantasy.FinishUnknown {
			fin = fantasy.FinishStop
			if calls {
				fin = fantasy.FinishToolCalls
			}
		}
		evs = append(evs, fantasy.Event{Kind: fantasy.EventFinish, Finish: fin})
	}
	return evs, nil
}

// toolInput normalizes c.Input and returns the text its deltas carry: the
// JSON itself, or for an Invalid call the raw text the JSON string holds.
func toolInput(c *fantasy.ToolCall) (string, error) {
	if !c.Invalid {
		if len(c.Input) == 0 {
			c.Input = jsontext.Value("{}")
		}
		if !c.Input.IsValid() {
			return "", fmt.Errorf("tool call input %q is not valid JSON; set Invalid for a cut-off call", c.Input)
		}
		return string(c.Input), nil
	}
	var raw string
	if c.Input.Kind() == '"' && c.Input.IsValid() {
		if err := json.Unmarshal(c.Input, &raw); err != nil {
			return "", err
		}
		return raw, nil
	}
	if !utf8.Valid(c.Input) {
		return "", fmt.Errorf("invalid tool call input is not UTF-8")
	}
	raw = string(c.Input)
	q, err := json.Marshal(raw)
	if err != nil {
		return "", err
	}
	c.Input = q
	return raw, nil
}

// halves splits s in two at a rune boundary, so consumers that only
// handle a single delta per part fail against the Fake as they would
// against a real stream.
func halves(s string) []string {
	if s == "" {
		return nil
	}
	i := len(s) / 2
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	if i == 0 {
		return []string{s}
	}
	return []string{s[:i], s[i:]}
}
