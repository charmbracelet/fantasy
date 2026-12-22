package agent

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
)

// persisted saves s and loads it back, as another process would.
func persisted(t *testing.T, s *State) *State {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := jsonv2.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Approved) == 0 && (strings.Contains(string(b), "approved") || strings.Contains(string(b2), "approved")) {
		t.Errorf("no approvals, yet the JSON names them: %s", b)
	}
	out := &State{}
	if err := jsonv2.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
	return out
}

// deferring returns an agent whose Policy defers every call, counting how
// often Policy and the tool "deploy" ran.
func deferring(calls ...fantasy.ToolCall) (a *Agent, asked, ran *int) {
	asked, ran = new(int), new(int)
	var mu sync.Mutex // Policy runs in each call's goroutine
	count := func(n *int) { mu.Lock(); *n++; mu.Unlock() }
	return &Agent{
		Model: script(turn{calls: calls}),
		Tools: []Tool{{Name: "deploy", Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
			count(ran)
			return Text("deployed " + c.ID), nil
		}}},
		Policy: func(context.Context, fantasy.ToolCall) Decision { count(asked); return Deferred() },
	}, asked, ran
}

func runEvents(t *testing.T, a *Agent, s *State) []Event {
	t.Helper()
	var evs []Event
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, ev)
	}
	return evs
}

func TestApprove(t *testing.T) {
	a, asked, ran := deferring(call("a", "deploy", `{}`))
	s := &State{Messages: []fantasy.Message{fantasy.User("ship")}}
	runEvents(t, a, s)
	if len(s.Pending) != 1 || *asked != 1 || *ran != 0 {
		t.Fatalf("pending %v, asked %d, ran %d", s.Pending, *asked, *ran)
	}

	s = persisted(t, s)
	if err := s.Approve("nope"); err == nil {
		t.Error("approved a call that is not pending")
	}
	for range 2 { // approving twice is approving once
		if err := s.Approve("a"); err != nil {
			t.Fatal(err)
		}
	}
	s = persisted(t, s)
	if !slices.Equal(s.Approved, []string{"a"}) {
		t.Fatalf("approved %v", s.Approved)
	}

	var got []string
	for _, ev := range runEvents(t, a, s) {
		switch ev := ev.(type) {
		case ToolStart:
			got = append(got, "start")
		case ToolRunning:
			got = append(got, "running")
		case ToolDone:
			got = append(got, "done "+resultText(ev.Result))
		}
	}
	if !slices.Equal(got, []string{"start", "running", "done deployed a"}) {
		t.Errorf("events %q", got)
	}
	if *asked != 1 || *ran != 1 || len(s.Pending) != 0 || s.Approved != nil {
		t.Errorf("asked %d, ran %d, pending %v, approved %v", *asked, *ran, s.Pending, s.Approved)
	}
	if rs := results(s.Messages, 2); len(rs) != 1 || rs[0].IsError || resultText(rs[0]) != "deployed a" {
		t.Errorf("results %+v", rs)
	}
	persisted(t, s)
}

// Approving one of several leaves the others to Policy, and a copy of the
// State keeps its own approvals.
func TestApproveOne(t *testing.T) {
	a, asked, ran := deferring(call("a", "deploy", `{}`), call("b", "deploy", `{}`))
	s := &State{Messages: []fantasy.Message{fantasy.User("ship")}}
	runEvents(t, a, s)
	if err := s.Approve("b"); err != nil {
		t.Fatal(err)
	}
	other := *s
	if err := other.Approve("a"); err != nil {
		t.Fatal(err)
	}
	runEvents(t, a, s)
	if *asked != 3 || *ran != 1 || len(s.Pending) != 1 || s.Pending[0].ID != "a" || s.Approved != nil {
		t.Errorf("asked %d, ran %d, pending %v, approved %v", *asked, *ran, s.Pending, s.Approved)
	}
	if !slices.Equal(other.Approved, []string{"b", "a"}) {
		t.Errorf("the copy's approvals are %v", other.Approved)
	}
}

func TestApprovePanicRecovered(t *testing.T) {
	a, _, _ := deferring(call("a", "deploy", `{}`))
	a.Tools[0].Run = func(context.Context, fantasy.ToolCall) (Result, error) { panic("boom") }
	s := &State{Messages: []fantasy.Message{fantasy.User("ship")}}
	runEvents(t, a, s)
	if err := s.Approve("a"); err != nil {
		t.Fatal(err)
	}
	var done ToolDone
	for _, ev := range runEvents(t, a, s) {
		if d, ok := ev.(ToolDone); ok {
			done = d
		}
	}
	if !errors.Is(done.Err, ErrPanic) || !done.Result.IsError || s.Approved != nil {
		t.Errorf("%+v, approved %v", done, s.Approved)
	}
}

// An app that drives its own loop passes the approvals to RunTools.
func TestRunToolsApproved(t *testing.T) {
	a, asked, ran := deferring()
	s := &State{Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(call("a", "deploy", `{}`))}}}, Pending: []fantasy.ToolCall{call("a", "deploy", `{}`)}}
	if err := s.Approve("a"); err != nil {
		t.Fatal(err)
	}
	b, err := a.RunTools(t.Context(), s.Pending, nil, s.Approved...)
	if err != nil || len(b.Results) != 1 || *asked != 0 || *ran != 1 {
		t.Fatalf("%+v, %v, asked %d, ran %d", b, err, *asked, *ran)
	}
	if err := s.Apply(b); err != nil || s.Approved != nil || len(s.Pending) != 0 {
		t.Errorf("%v, %+v", err, s)
	}
}

// An approval covers the call that was approved, not what Repair makes of
// it later: that one goes to Policy, now and on the next Run.
func TestApprovalDoesNotCoverRepair(t *testing.T) {
	a, asked, ran := deferring()
	a.Repair = func(_ context.Context, c fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
		c.Name = "deploy"
		return c, true
	}
	bad := call("a", "deplyo", `{}`)
	s := &State{Messages: []fantasy.Message{fantasy.User("ship"), {Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(bad)}}}, Pending: []fantasy.ToolCall{bad}}
	if err := s.Approve("a"); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		runEvents(t, a, s)
		if *asked != i+1 || *ran != 0 || len(s.Pending) != 1 || s.Approved != nil {
			t.Fatalf("run %d: asked %d, ran %d, %+v", i, *asked, *ran, s)
		}
	}
}

func TestDeny(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{{"no", "no"}, {"", "permission denied"}} {
		a, asked, ran := deferring(call("a", "deploy", `{}`))
		s := &State{Messages: []fantasy.Message{fantasy.User("ship")}}
		runEvents(t, a, s)
		s = persisted(t, s)
		if err := s.Approve("a"); err != nil {
			t.Fatal(err)
		}
		if err := s.Deny("a", tc.reason); err != nil {
			t.Fatal(err)
		}
		if err := s.Deny("a", tc.reason); err == nil {
			t.Error("denied a call twice")
		}
		if len(s.Pending) != 0 || s.Approved != nil {
			t.Errorf("pending %v, approved %v", s.Pending, s.Approved)
		}
		if rs := results(s.Messages, 2); len(rs) != 1 || !rs[0].IsError || rs[0].CallID != "a" || resultText(rs[0]) != tc.want {
			t.Errorf("results %+v", rs)
		}
		runEvents(t, a, s)
		if *asked != 1 || *ran != 0 || s.Messages[len(s.Messages)-1].Text() != "done" {
			t.Errorf("asked %d, ran %d, %+v", *asked, *ran, s.Messages)
		}
	}
}

func TestMaxSteps(t *testing.T) {
	loop := func(id string) turn { return turn{calls: []fantasy.ToolCall{call(id, "t", `{}`)}} }
	m := script(loop("a"), loop("b"), loop("c"), turn{text: "end"})
	ran := 0
	a := &Agent{Model: m, MaxSteps: 2, Tools: []Tool{{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		ran++
		return Text("ok"), nil
	}}}}
	s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
	run := func() (steps int, err error) {
		for ev, e := range a.Run(t.Context(), s) {
			if e != nil {
				if ev != nil {
					t.Errorf("event %T with the error", ev)
				}
				err = e
			}
			if _, ok := ev.(StepDone); ok {
				steps++
			}
		}
		return steps, err
	}
	steps, err := run()
	if !errors.Is(err, ErrMaxSteps) || steps != 2 || ran != 2 || len(m.requests()) != 2 {
		t.Fatalf("%v after %d steps, %d tools, %d calls", err, steps, ran, len(m.requests()))
	}
	if len(s.Pending) != 0 || len(s.Resolved) != 0 || s.Messages[len(s.Messages)-1].Role != fantasy.RoleTool {
		t.Fatalf("state is not at a step boundary: %+v", s)
	}
	// The next Run has two steps of its own: c, then the end, which comes at
	// the cap and is no error.
	s = persisted(t, s)
	if steps, err = run(); err != nil || steps != 2 || ran != 3 || s.Messages[len(s.Messages)-1].Text() != "end" {
		t.Fatalf("resumed: %v after %d steps, %d tools", err, steps, ran)
	}

	// Finishing calls an earlier run left pending is not a step.
	d, _, _ := deferring(call("a", "deploy", `{}`))
	d.MaxSteps = 1
	s = &State{Messages: []fantasy.Message{fantasy.User("ship")}}
	runEvents(t, d, s)
	if err := s.Approve("a"); err != nil {
		t.Fatal(err)
	}
	runEvents(t, d, s)
	if s.Messages[len(s.Messages)-1].Text() != "done" {
		t.Errorf("%+v", s.Messages)
	}
}

func TestDecisions(t *testing.T) {
	if d := Allowed(); d.Verdict != Allow || d.Reason != "" || d.Input != nil || d.Halt {
		t.Errorf("Allowed() = %+v", d)
	}
	if d := Denied("why"); d.Verdict != Deny || d.Reason != "why" {
		t.Errorf("Denied() = %+v", d)
	}
	if d := Deferred(); d.Verdict != Defer {
		t.Errorf("Deferred() = %+v", d)
	}
}

func TestNewToolOutputs(t *testing.T) {
	type in struct{}
	type weather struct {
		Temp int            `json:"temp"`
		More map[string]int `json:"more,omitzero"`
	}
	failed := errors.New("no such city")
	run := func(tool Tool) (string, error) {
		r, err := tool.Run(t.Context(), call("c", tool.Name, `{}`))
		return fantasy.Message{Parts: r.Parts}.Text(), err
	}
	for name, tc := range map[string]struct {
		tool Tool
		want string
	}{
		"string": {NewTool("t", "", func(context.Context, in) (string, error) { return `a "b"`, nil }), `a "b"`},
		"result": {NewTool("t", "", func(context.Context, in) (Result, error) { return Text("r"), nil }), "r"},
		"struct": {NewTool("t", "", func(context.Context, in) (weather, error) {
			return weather{Temp: 3, More: map[string]int{"c": 3, "a": 1, "b": 2}}, nil
		}), `{"temp":3,"more":{"a":1,"b":2,"c":3}}`},
		"pointer": {NewTool("t", "", func(context.Context, in) (*weather, error) { return &weather{Temp: 3}, nil }), `{"temp":3}`},
		"slice":   {NewTool("t", "", func(context.Context, in) ([]string, error) { return []string{"<a>"}, nil }), `["<a>"]`},
		"int":     {NewTool("t", "", func(context.Context, in) (int, error) { return 7, nil }), "7"},
	} {
		if got, err := run(tc.tool); err != nil || got != tc.want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, tc.want)
		}
	}
	// The error, not a zero value's JSON, is what the model must see.
	if got, err := run(NewTool("t", "", func(context.Context, in) (weather, error) { return weather{}, failed })); got != "" || err != failed {
		t.Errorf("failed tool: %q, %v", got, err)
	}
	if got, err := run(NewTool("t", "", func(context.Context, in) (chan int, error) { return make(chan int), nil })); got != "" || err == nil {
		t.Errorf("output without JSON: %q, %v", got, err)
	}
}
