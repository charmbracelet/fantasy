package agent

import (
	"context"
	"testing"

	"charm.land/fantasy/v2"
)

// TestForcedToolChoiceOncePerTurn: a required or named choice applies until
// the model calls a tool in the current turn; forcing it every step would
// loop forever (each forced call is answered, then forced again).
func TestForcedToolChoiceOncePerTurn(t *testing.T) {
	for _, mode := range []fantasy.ToolChoiceMode{fantasy.ToolRequired, fantasy.ToolNamed} {
		tool := Tool{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Result{}, nil }}
		m := script(turn{calls: []fantasy.ToolCall{call("c1", "t", `{}`)}}, turn{text: "done"})
		a := &Agent{Model: m, Tools: []Tool{tool}, Request: fantasy.Request{ToolChoice: fantasy.ToolChoice{Mode: mode, Name: "t"}}}
		s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
		if _, err := runAll(t, a, t.Context(), s); err != nil {
			t.Fatal(err)
		}
		if len(m.reqs) != 2 {
			t.Fatalf("mode %v: %d model calls", mode, len(m.reqs))
		}
		if got := m.reqs[0].ToolChoice.Mode; got != mode {
			t.Errorf("mode %v: first step sent %v", mode, got)
		}
		if got := m.reqs[1].ToolChoice; got != (fantasy.ToolChoice{}) {
			t.Errorf("mode %v: second step sent %+v, want auto", mode, got)
		}
		// A new user turn forces again.
		s.Messages = append(s.Messages, fantasy.User("again"))
		m.turns = append(m.turns, turn{text: "ok"})
		if _, err := runAll(t, a, t.Context(), s); err != nil {
			t.Fatal(err)
		}
		if got := m.reqs[2].ToolChoice.Mode; got != mode {
			t.Errorf("mode %v: new turn sent %v", mode, got)
		}
	}
}

// TestKeepToolChoice: with KeepToolChoice the choice stays forced, for
// agents that end on a halting tool.
func TestKeepToolChoice(t *testing.T) {
	finish := Tool{Name: "finish", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Result{}, ErrHalt }}
	other := Tool{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Result{}, nil }}
	m := script(turn{calls: []fantasy.ToolCall{call("c1", "t", `{}`)}}, turn{calls: []fantasy.ToolCall{call("c2", "finish", `{}`)}})
	a := &Agent{Model: m, Tools: []Tool{other, finish}, KeepToolChoice: true,
		Request: fantasy.Request{ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolRequired}}}
	s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if len(m.reqs) != 2 || m.reqs[1].ToolChoice.Mode != fantasy.ToolRequired {
		t.Fatalf("%d calls, second choice %+v", len(m.reqs), m.reqs[len(m.reqs)-1].ToolChoice)
	}
}

// TestForcedChoiceAfterInvalidCall: a failed call still counts as the
// forced call, so the next step is auto.
func TestForcedChoiceAfterInvalidCall(t *testing.T) {
	m := script(turn{calls: []fantasy.ToolCall{call("c1", "missing", `{}`)}}, turn{text: "done"})
	a := &Agent{Model: m, Tools: []Tool{{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Result{}, nil }}},
		Request: fantasy.Request{ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolRequired}}}
	s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if len(m.reqs) != 2 || m.reqs[1].ToolChoice.Mode != fantasy.ToolAuto {
		t.Fatalf("%d calls, second choice %+v", len(m.reqs), m.reqs[len(m.reqs)-1].ToolChoice)
	}
}
