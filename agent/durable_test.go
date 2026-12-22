package agent_test

import (
	"context"
	"encoding/json/v2"
	"iter"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
)

// replies answers the n-th request with replies[n].
func replies(rs ...fantasy.Message) fantasy.Model {
	return fantasy.ModelFunc(func(_ context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		n := 0
		for _, m := range req.Messages {
			if m.Role == fantasy.RoleAssistant {
				n++
			}
		}
		msg := rs[n]
		return func(yield func(fantasy.Event, error) bool) {
			evs := []fantasy.Event{{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}}}
			fin := fantasy.FinishStop
			for i := range msg.Parts {
				if msg.Parts[i].Kind == fantasy.PartToolCall {
					fin = fantasy.FinishToolCalls
				}
				evs = append(evs, fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: &msg.Parts[i]})
			}
			evs = append(evs, fantasy.Event{Kind: fantasy.EventFinish, Finish: fin})
			for _, ev := range evs {
				if !yield(ev, nil) {
					return
				}
			}
		}
	})
}

// TestDurableLoop drives Step, RunTools and State.Apply by hand, persisting
// State between every step, as a DB-backed server would.
func TestDurableLoop(t *testing.T) {
	calls := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
		fantasy.ToolCallPart(fantasy.ToolCall{ID: "a", Name: "read", Input: []byte(`{}`)}),
		fantasy.ToolCallPart(fantasy.ToolCall{ID: "b", Name: "deploy", Input: []byte(`{}`)}),
		fantasy.ToolCallPart(fantasy.ToolCall{ID: "c", Name: "read", Input: []byte(`{}`)}),
	}}
	a := &agent.Agent{
		Model: replies(calls, fantasy.Assistant("shipped")),
		Tools: []agent.Tool{
			{Name: "read", Parallel: true, Run: func(_ context.Context, c fantasy.ToolCall) (agent.Result, error) {
				return agent.Text("read " + c.ID), nil
			}},
			{Name: "deploy", Run: func(context.Context, fantasy.ToolCall) (agent.Result, error) {
				t.Error("deferred call ran")
				return agent.Result{}, nil
			}},
		},
		Policy: func(_ context.Context, c fantasy.ToolCall) agent.Decision {
			if c.Name == "deploy" {
				return agent.Decision{Verdict: agent.Defer}
			}
			return agent.Decision{Verdict: agent.Allow}
		},
	}
	save := func(s *agent.State) []byte {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	load := func(b []byte) *agent.State {
		s := &agent.State{}
		if err := json.Unmarshal(b, s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	s := &agent.State{Messages: []fantasy.Message{fantasy.User("ship it")}}
	rd, err := a.Step(t.Context(), s, nil)
	if err != nil || len(rd.Calls) != 3 {
		t.Fatalf("step: %v %+v", err, rd)
	}
	db := save(s)

	s = load(db)
	b, err := a.RunTools(t.Context(), s.Pending, nil)
	if err != nil || len(b.Results) != 2 || len(b.Pending) != 1 {
		t.Fatalf("batch %+v", b)
	}
	if err := s.Apply(b); err != nil {
		t.Fatal(err)
	}
	db = save(s)

	// Approved later, by someone else, from the DB.
	s = load(db)
	if err := s.Resolve("b", agent.Text("deployed"), nil); err != nil {
		t.Fatal(err)
	}
	db = save(s)

	s = load(db)
	rd, err = a.Step(t.Context(), s, nil)
	if err != nil || rd.Response.Text() != "shipped" || len(s.Pending) != 0 {
		t.Fatalf("final step: %v %+v", err, rd)
	}
	tool := s.Messages[2]
	if tool.Role != fantasy.RoleTool || len(tool.Parts) != 3 {
		t.Fatalf("tool message %+v", tool)
	}
	for i, want := range []string{"read a", "deployed", "read c"} {
		r := tool.Parts[i].ToolResult
		if got := (fantasy.Message{Parts: r.Parts}).Text(); got != want || r.CallID != "abc"[i:i+1] {
			t.Errorf("result %d: %s %q", i, r.CallID, got)
		}
	}
}
