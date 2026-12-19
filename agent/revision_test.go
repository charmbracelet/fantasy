package agent

import (
	"context"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"errors"
	"iter"
	"reflect"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// ui is what a streaming UI builds from agent events: it resets on every
// ResponseStart, as the event's doc asks.
type ui struct {
	starts int
	text   strings.Builder
	inputs map[string]*strings.Builder // by CallID, from ToolInputStart
	order  []string
}

func (u *ui) add(ev Event) {
	switch ev := ev.(type) {
	case ResponseStart:
		u.starts++
		u.text.Reset()
		u.inputs, u.order = map[string]*strings.Builder{}, nil
	case TextDelta:
		u.text.WriteString(ev.Text)
	case ToolInputStart:
		if u.inputs == nil {
			u.inputs = map[string]*strings.Builder{}
		}
		u.inputs[ev.CallID] = &strings.Builder{}
		u.order = append(u.order, ev.CallID+":"+ev.Name)
	case ToolInputDelta:
		if b := u.inputs[ev.CallID]; b != nil {
			b.WriteString(ev.Delta)
		}
	}
}

// input is the streamed input of call id, "" if it never started.
func (u *ui) input(id string) string {
	if b := u.inputs[id]; b != nil {
		return b.String()
	}
	return ""
}

func TestStepStartEvents(t *testing.T) {
	// "dup" is already used in history, so Step renames the call: the
	// ToolInputStart must carry the name history will.
	history := []fantasy.Message{
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(call("dup", "t", `{}`))}},
		{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: "dup", Name: "t"})}},
		fantasy.User("again"),
	}
	a := &Agent{Model: script(turn{text: "ok", calls: []fantasy.ToolCall{call("dup", "t", `{"a":1}`), call("", "u", `{}`)}})}
	s := &State{Messages: history}
	var evs []Event
	u := &ui{}
	rd, err := a.Step(t.Context(), s, func(ev Event) bool { evs = append(evs, ev); u.add(ev); return true })
	if err != nil {
		t.Fatal(err)
	}
	if rs, ok := evs[0].(ResponseStart); !ok || rs.Info == nil || rs.Info.ID != "resp" {
		t.Fatalf("first event %#v", evs[0])
	}
	if u.starts != 1 || strings.Join(u.order, " ") != "dup_1:t call_1:u" {
		t.Errorf("starts %d tool inputs %v", u.starts, u.order)
	}
	for i, c := range rd.Calls {
		if !strings.HasPrefix(u.order[i], c.ID+":") || u.input(c.ID) != string(c.Input) {
			t.Errorf("call %d %+v, UI saw %v %q", i, c, u.order, u.input(c.ID))
		}
	}
	var starts []ToolInputStart
	for _, ev := range evs {
		if ts, ok := ev.(ToolInputStart); ok {
			starts = append(starts, ts)
		}
	}
	if len(starts) != 2 || starts[0].Index != 1 || starts[1].Index != 2 {
		t.Errorf("ToolInputStart %+v", starts)
	}
}

// restart plays attempts back to back in one stream, the way a retrying
// middleware below Step would after output had started.
func restart(attempts ...[]fantasy.Event) fantasy.Model {
	return fantasy.ModelFunc(func(context.Context, *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		return func(yield func(fantasy.Event, error) bool) {
			for _, evs := range attempts {
				for _, ev := range evs {
					if !yield(ev, nil) {
						return
					}
				}
			}
		}
	})
}

// A retry below Step after output: without a fresh start the UI showed
// "hellohello" while history held "hello" (the consumer report's
// TestRetryAfterOutputCorruptsAccumulator). Now both agree, tool call IDs
// are not bumped by the abandoned attempt, and State.Usage counts both.
func TestRetryBelowStep(t *testing.T) {
	full := turn{text: "hello", calls: []fantasy.ToolCall{call("c1", "t", `{"a":1}`)}, usage: fantasy.Usage{InputTokens: 10, OutputTokens: 5}}.events()
	cut := append(full[:4:4], // start, part start, two text deltas
		fantasy.Event{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 10}},
		fantasy.Event{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c1", Name: "t"}}},
		fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `{"a"`},
		fantasy.Event{Kind: fantasy.EventKeepalive})
	a := &Agent{Model: restart(cut, full), Tools: []Tool{{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ran"), nil }}}}
	s := &State{Messages: []fantasy.Message{fantasy.User("hi")}}
	u := &ui{}
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		u.add(ev)
		if _, ok := ev.(StepDone); ok {
			break
		}
	}
	committed := s.Messages[1]
	if u.starts != 2 || u.text.String() != committed.Text() || committed.Text() != "hello" {
		t.Errorf("UI %q after %d starts, committed %q", u.text.String(), u.starts, committed.Text())
	}
	calls := committed.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "c1" || strings.Join(u.order, " ") != "c1:t" || u.input("c1") != `{"a":1}` {
		t.Errorf("calls %+v, UI tool inputs %v", calls, u.order)
	}
	if s.Usage != (fantasy.Usage{InputTokens: 20, OutputTokens: 5}) {
		t.Errorf("usage %+v, want both attempts", s.Usage)
	}
}

func TestStepIgnoresKeepalive(t *testing.T) {
	evs := turn{text: "hi"}.events()
	var raw []fantasy.Event
	for _, ev := range evs {
		raw = append(raw, fantasy.Event{Kind: fantasy.EventKeepalive}, ev)
	}
	a := &Agent{Model: script(turn{raw: raw})}
	s := &State{}
	n := 0
	if _, err := a.Step(t.Context(), s, func(Event) bool { n++; return true }); err != nil {
		t.Fatal(err)
	}
	if len(s.Messages) != 1 || s.Messages[0].Text() != "hi" || n != 3 { // ResponseStart, two deltas
		t.Errorf("messages %+v, %d events", s.Messages, n)
	}
}

func TestNextRequest(t *testing.T) {
	hint := &fantasy.CacheHint{TTL: time.Hour}
	m := script(turn{calls: []fantasy.ToolCall{call("1", "t", `{}`)}}, turn{text: "done"})
	a := &Agent{
		Model:   m,
		Request: fantasy.Request{Model: "x", ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolRequired}},
		Tools:   []Tool{{Name: "t", Cache: hint, Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil }}},
	}
	s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
	var want []*fantasy.Request
	want = append(want, a.NextRequest(s))
	if _, err := a.Step(t.Context(), s, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(a.RunTools(t.Context(), s.Pending, nil)); err != nil {
		t.Fatal(err)
	}
	want = append(want, a.NextRequest(s))
	if _, err := a.Step(t.Context(), s, nil); err != nil {
		t.Fatal(err)
	}
	got := m.requests()
	for i := range want {
		if !reflect.DeepEqual(*want[i], got[i]) {
			t.Errorf("request %d: NextRequest %+v, sent %+v", i, *want[i], got[i])
		}
	}
	if want[0].ToolChoice.Mode != fantasy.ToolRequired || want[1].ToolChoice.Mode != fantasy.ToolAuto {
		t.Errorf("tool choice rule not applied: %v then %v", want[0].ToolChoice, want[1].ToolChoice)
	}
	if c := want[0].Tools[0].Cache; c == nil || *c != *hint {
		t.Errorf("Tool.Cache not in the spec: %+v", want[0].Tools[0])
	}
}

// State is what apps persist; a cache hint inside it must survive both
// JSON packages in the duration-string form.
func TestStateJSONWithCacheHint(t *testing.T) {
	in := State{
		Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{{Kind: fantasy.PartText, Text: "x", Cache: &fantasy.CacheHint{TTL: time.Hour}}}}},
		Pending:  []fantasy.ToolCall{call("1", "t", `{}`)},
		Usage:    fantasy.Usage{InputTokens: 3},
	}
	for name, c := range map[string]struct {
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{
		"v2": {func(v any) ([]byte, error) { return json.Marshal(v) }, func(b []byte, v any) error { return json.Unmarshal(b, v) }},
		"v1": {jsonv1.Marshal, jsonv1.Unmarshal},
	} {
		b, err := c.marshal(in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(string(b), `"cache":{"ttl":"1h0m0s"}`) {
			t.Errorf("%s: %s", name, b)
		}
		var out State
		if err := c.unmarshal(b, &out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(out, in) {
			t.Errorf("%s: round trip %+v", name, out)
		}
	}
}

func TestConfirmDeniesWithoutConfirmer(t *testing.T) {
	ran := false
	tool := Tool{Name: "rm", Run: func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
		if err := Confirm(ctx, "rm -rf /"); err != nil {
			return Result{}, err
		}
		ran = true
		return Text("gone"), nil
	}}
	inner := &Agent{Model: script(turn{calls: []fantasy.ToolCall{call("1", "rm", `{}`)}}), Tools: []Tool{tool}}
	s := &State{}
	var done ToolDone
	for ev, err := range inner.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := ev.(ToolDone); ok {
			done = d
		}
	}
	if ran || !errors.Is(done.Err, ErrDenied) || !done.Result.IsError {
		t.Errorf("ran %v done %+v", ran, done)
	}
}
