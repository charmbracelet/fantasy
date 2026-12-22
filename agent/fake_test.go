package agent

import (
	"context"
	"encoding/json/jsontext"
	"iter"
	"slices"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
)

// turn is one scripted model response.
type turn struct {
	text     string
	calls    []fantasy.ToolCall
	finish   fantasy.FinishReason // zero: tool_calls when there are calls, else stop
	usage    fantasy.Usage
	err      error           // yielded after the parts, instead of a finish
	openLast bool            // start the last call but never end it
	extra    []fantasy.Part  // parts after the calls (provider tool results)
	raw      []fantasy.Event // replaces everything above
}

// fake plays back turns, one per Stream call, and records the requests.
type fake struct {
	mu    sync.Mutex
	turns []turn
	reqs  []fantasy.Request
}

func script(turns ...turn) *fake { return &fake{turns: turns} }

func (f *fake) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	f.mu.Lock()
	n := len(f.reqs)
	r := *req
	r.Messages = slices.Clone(req.Messages)
	f.reqs = append(f.reqs, r)
	f.mu.Unlock()
	t := turn{text: "done"}
	if n < len(f.turns) {
		t = f.turns[n]
	}
	return func(yield func(fantasy.Event, error) bool) {
		for _, ev := range t.events() {
			if err := ctx.Err(); err != nil {
				yield(fantasy.Event{}, err)
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
		if t.err != nil {
			yield(fantasy.Event{}, t.err)
		}
	}
}

func (f *fake) requests() []fantasy.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

func (t turn) events() []fantasy.Event {
	if t.raw != nil {
		return t.raw
	}
	evs := []fantasy.Event{{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp", Model: "fake"}}}
	idx := 0
	if t.text != "" {
		evs = append(evs, fantasy.Event{Kind: fantasy.EventPartStart, Index: idx, Part: &fantasy.Part{Kind: fantasy.PartText}})
		half := len(t.text) / 2
		for _, d := range []string{t.text[:half], t.text[half:]} {
			if d != "" {
				evs = append(evs, fantasy.Event{Kind: fantasy.EventTextDelta, Index: idx, Delta: d})
			}
		}
		p := fantasy.TextPart(t.text)
		evs = append(evs, fantasy.Event{Kind: fantasy.EventPartEnd, Index: idx, Part: &p})
		idx++
	}
	for i, c := range t.calls {
		evs = append(evs,
			fantasy.Event{Kind: fantasy.EventPartStart, Index: idx, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: c.ID, Name: c.Name}}},
			fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: idx, Delta: string(c.Input)},
		)
		if !(t.openLast && i == len(t.calls)-1) {
			p := fantasy.ToolCallPart(c)
			evs = append(evs, fantasy.Event{Kind: fantasy.EventPartEnd, Index: idx, Part: &p})
		}
		idx++
	}
	for _, p := range t.extra {
		p := p
		evs = append(evs,
			fantasy.Event{Kind: fantasy.EventPartStart, Index: idx, Part: &fantasy.Part{Kind: p.Kind}},
			fantasy.Event{Kind: fantasy.EventPartEnd, Index: idx, Part: &p})
		idx++
	}
	if t.usage != (fantasy.Usage{}) {
		u := t.usage
		evs = append(evs, fantasy.Event{Kind: fantasy.EventUsage, Usage: &u})
	}
	if t.err == nil {
		fin := t.finish
		if fin == 0 {
			fin = fantasy.FinishStop
			if len(t.calls) > 0 {
				fin = fantasy.FinishToolCalls
			}
		}
		evs = append(evs, fantasy.Event{Kind: fantasy.EventFinish, Finish: fin})
	}
	return evs
}

// runTools runs one batch of an Agent whose tools are valid.
func runTools(t testing.TB, a *Agent, calls []fantasy.ToolCall, yield func(Event) bool) Batch {
	t.Helper()
	b, err := a.RunTools(t.Context(), calls, yield)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func call(id, name, input string) fantasy.ToolCall {
	return fantasy.ToolCall{ID: id, Name: name, Input: jsontext.Value(input)}
}

// results returns the tool results of the tool message at msgs[i].
func results(msgs []fantasy.Message, i int) []fantasy.ToolResult {
	var out []fantasy.ToolResult
	for _, p := range msgs[i].Parts {
		if p.Kind == fantasy.PartToolResult {
			out = append(out, *p.ToolResult)
		}
	}
	return out
}

func resultText(r fantasy.ToolResult) string {
	return fantasy.Message{Parts: r.Parts}.Text()
}
