package agent

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"iter"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// TestBusyGuardCopyAtStepDone: copying State during a run (the documented
// StepDone point) shares the busy guard, so the copy is busy while the
// original runs and free once it ends. A copy taken between runs is free.
func TestBusyGuardCopyAtStepDone(t *testing.T) {
	m := script(turn{text: "first"}, turn{text: "second"}, turn{text: "third"})
	a := &Agent{Model: m}
	s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
	var copyDuringRun *State
	var copyBusyWhileRunning bool
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := ev.(StepDone); ok {
			cp := *s
			copyDuringRun = &cp
			// The original run still holds the shared guard during this yield.
			if _, err := a.Step(t.Context(), copyDuringRun, nil); errors.Is(err, ErrBusy) {
				copyBusyWhileRunning = true
			}
		}
	}
	if copyDuringRun == nil {
		t.Fatal("no StepDone seen")
	}
	if !copyBusyWhileRunning {
		t.Fatal("copy taken during Run was not busy while the original still held the guard")
	}
	// Original run has ended and released the guard: the copy is free now.
	if _, err := runAll(t, a, t.Context(), copyDuringRun); err != nil {
		t.Fatalf("Run on copy after original ended: %v", err)
	}

	// A copy taken between runs is free straight away.
	between := *copyDuringRun
	if _, err := runAll(t, a, t.Context(), &between); err != nil {
		t.Fatalf("Run on copy taken between runs: %v", err)
	}
}

func TestRequestIsFullyPerRun(t *testing.T) {
	hint := &fantasy.CacheHint{TTL: time.Hour}
	temp := 0.5
	topP := 0.7
	topK := 3
	template := fantasy.Request{
		Model:       "m",
		System:      []fantasy.Part{fantasy.TextPart("sys")},
		Tools:       []fantasy.ToolSpec{{Name: "rt", Schema: jsontext.Value(`{"type":"object"}`), Extra: map[string]jsontext.Value{"k": jsontext.Value(`1`)}, Cache: &fantasy.CacheHint{TTL: time.Hour}}},
		Header:      map[string][]string{"X-Test": {"base"}},
		Extra:       map[string]jsontext.Value{"k": jsontext.Value(`1`)},
		Options:     []fantasy.Option{testOption{N: 1}},
		Stop:        []string{"stop"},
		Temperature: &temp,
		TopP:        &topP,
		TopK:        &topK,
		Reasoning:   &fantasy.ReasoningConfig{Effort: fantasy.EffortLow, Budget: 100},
		Output:      &fantasy.OutputSchema{Name: "out", Schema: jsontext.Value(`{"type":"object"}`)},
	}
	toolSchema := jsontext.Value(`{"type":"object"}`)
	inner := script(turn{text: "hi"})
	model := fantasy.ModelFunc(func(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		// Mutate everything the request isolation promises to copy.
		req.Header.Set("X-Test", "mutated")
		req.Extra["k"][0] = '9'
		req.Extra["added"] = jsontext.Value(`9`)
		req.Stop[0] = "mutated"
		*req.Temperature = 9
		*req.TopP = 9
		*req.TopK = 9
		req.Reasoning.Budget = 999
		req.Reasoning.Effort = fantasy.EffortHigh
		req.Output.Name = "mutated"
		req.Output.Schema[0] = 'X'
		req.System[0].Text = "mutated"
		req.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "mutated"}
		req.Options[0] = testOption{N: 99}
		for i := range req.Tools {
			req.Tools[i].Name = "mutated"
			req.Tools[i].Schema[0] = 'X'
			if req.Tools[i].Extra != nil {
				req.Tools[i].Extra["k"][0] = '9'
			}
			if req.Tools[i].Cache != nil {
				req.Tools[i].Cache.TTL = time.Minute
			}
		}
		// Appending must not write State's history.
		req.Messages = append(req.Messages, fantasy.User("injected"))
		return inner.Stream(ctx, req)
	})
	a := &Agent{
		Model:   model,
		Request: template,
		Tools: []Tool{{
			Name: "t", Schema: toolSchema, Cache: hint, Parallel: true,
			Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil },
		}},
	}
	s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
	// NextRequest is isolated too.
	nr := a.NextRequest(s)
	nr.Header.Set("X-Test", "changed")
	nr.Stop[0] = "changed"
	*nr.Temperature = 99
	nr.Output.Schema[0] = 'Y'
	nr.Tools[len(nr.Tools)-1].Schema[0] = 'Y'
	nr.Tools[len(nr.Tools)-1].Cache.TTL = 0
	nr.Extra["k"][0] = '8'
	if err := s.Apply(runTools(t, a, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}

	if a.Request.Model != "m" || a.Request.System[0].Text != "sys" ||
		a.Request.Header.Get("X-Test") != "base" || len(a.Request.Header) != 1 ||
		string(a.Request.Extra["k"]) != `1` || len(a.Request.Extra) != 1 ||
		a.Request.Stop[0] != "stop" ||
		*a.Request.Temperature != 0.5 || *a.Request.TopP != 0.7 || *a.Request.TopK != 3 ||
		a.Request.Reasoning.Budget != 100 || a.Request.Reasoning.Effort != fantasy.EffortLow ||
		a.Request.Output.Name != "out" || string(a.Request.Output.Schema) != `{"type":"object"}` ||
		len(a.Request.Options) != 1 || a.Request.Options[0].(testOption).N != 1 ||
		a.Request.ToolChoice.Mode != fantasy.ToolAuto {
		t.Fatalf("template mutated: %+v", a.Request)
	}
	if a.Request.Tools[0].Name != "rt" || string(a.Request.Tools[0].Schema) != `{"type":"object"}` ||
		string(a.Request.Tools[0].Extra["k"]) != `1` || a.Request.Tools[0].Cache.TTL != time.Hour {
		t.Fatalf("template tool spec mutated: %+v", a.Request.Tools[0])
	}
	if a.Tools[0].Schema[0] != '{' || a.Tools[0].Cache.TTL != time.Hour {
		t.Fatalf("Agent.Tools mutated: %s %v", a.Tools[0].Schema, a.Tools[0].Cache)
	}
	if len(s.Messages) != 2 || s.Messages[0].Text() != "go" || s.Messages[1].Text() != "hi" {
		t.Fatalf("State mutated: %+v", s.Messages)
	}
}

type round2Inner struct {
	Street string `json:"street"`
}

type round2In struct {
	Name   string      `json:"name"`
	Nested round2Inner `json:"nested"`
}

type round2Link struct {
	ID   int         `json:"id"`
	Next *round2Link `json:"next"`
}

type round2List struct {
	Items []round2Inner `json:"items"`
}

func TestNewToolRecursiveStrictInput(t *testing.T) {
	direct := func(tool Tool, input string) (Result, error) {
		return tool.Run(t.Context(), fantasy.ToolCall{ID: "1", Name: tool.Name, Input: jsontext.Value(input)})
	}
	t.Run("nested required missing", func(t *testing.T) {
		called := 0
		tool := NewTool("t", "", func(context.Context, round2In) (string, error) { called++; return "ok", nil })
		_, err := direct(tool, `{"name":"a","nested":{}}`)
		if err == nil || !strings.Contains(err.Error(), "street") || called != 0 {
			t.Fatalf("err %v called %d", err, called)
		}
		_, err = direct(tool, `{"name":"a","nested":{"street":"s","typo":1}}`)
		if err == nil || !strings.Contains(err.Error(), "typo") || called != 0 {
			t.Fatalf("nested unknown member err %v called %d", err, called)
		}
	})
	t.Run("null for non-nullable required string", func(t *testing.T) {
		called := 0
		tool := NewTool("t", "", func(context.Context, round2In) (string, error) { called++; return "ok", nil })
		_, err := direct(tool, `{"name":null,"nested":{"street":"s"}}`)
		if err == nil || !strings.Contains(err.Error(), "name") || !strings.Contains(err.Error(), "null") || called != 0 {
			t.Fatalf("err %v called %d", err, called)
		}
		_, err = direct(tool, `{"name":"a","nested":{"street":null}}`)
		if err == nil || !strings.Contains(err.Error(), "street") || called != 0 {
			t.Fatalf("nested null err %v called %d", err, called)
		}
	})
	t.Run("null for nullable pointer", func(t *testing.T) {
		var got round2Link
		called := 0
		tool := NewTool("link", "", func(_ context.Context, in round2Link) (string, error) {
			called++
			got = in
			return "ok", nil
		})
		if _, err := direct(tool, `{"id":1,"next":null}`); err != nil || called != 1 || got.ID != 1 || got.Next != nil {
			t.Fatalf("err %v called %d got %+v", err, called, got)
		}
		if _, err := direct(tool, `{"id":1,"next":{"id":2,"next":null}}`); err != nil || called != 2 || got.Next == nil || got.Next.ID != 2 || got.Next.Next != nil {
			t.Fatalf("nested err %v called %d got %+v", err, called, got)
		}
		if _, err := direct(tool, `{"id":1,"next":{}}`); err == nil || !strings.Contains(err.Error(), "id") || called != 2 {
			t.Fatalf("nested missing required err %v called %d", err, called)
		}
	})
	t.Run("valid nested object", func(t *testing.T) {
		var got round2In
		called := 0
		tool := NewTool("t", "", func(_ context.Context, in round2In) (string, error) {
			called++
			got = in
			return "ok", nil
		})
		if _, err := direct(tool, `{"name":"a","nested":{"street":"s"}}`); err != nil || called != 1 || got.Name != "a" || got.Nested.Street != "s" {
			t.Fatalf("err %v called %d got %+v", err, called, got)
		}
	})
	t.Run("array element required", func(t *testing.T) {
		called := 0
		tool := NewTool("list", "", func(context.Context, round2List) (string, error) { called++; return "ok", nil })
		_, err := direct(tool, `{"items":[{"street":"ok"},{}]}`)
		if err == nil || !strings.Contains(err.Error(), "items[1].street") || called != 0 {
			t.Fatalf("err %v called %d", err, called)
		}
		if _, err := direct(tool, `{"items":[{"street":"ok"}]}`); err != nil || called != 1 {
			t.Fatalf("valid err %v called %d", err, called)
		}
	})
}

func TestToolAndResolveErrorsNormalizeCanceled(t *testing.T) {
	check := func(t *testing.T, err, target error, wantKind fantasy.ErrorKind) {
		t.Helper()
		if err == nil {
			t.Fatal("nil error")
		}
		if !errors.Is(err, target) || !errors.Is(err, fantasy.ErrCanceled) || fantasy.KindOf(err) != fantasy.ErrCanceled {
			t.Fatalf("err %v: Is target %v Is ErrCanceled %v KindOf %v", err, errors.Is(err, target), errors.Is(err, fantasy.ErrCanceled), fantasy.KindOf(err))
		}
		var fe *fantasy.Error
		if !errors.As(err, &fe) || fe.Kind != fantasy.ErrCanceled || !errors.Is(fe.Cause, target) {
			t.Fatalf("err %v is not *fantasy.Error{ErrCanceled, Cause: target}", err)
		}
	}
	for _, tc := range []struct {
		name   string
		target error
		wrap   func() error
	}{
		{"canceled", context.Canceled, func() error { return fmt.Errorf("tool stopped: %w", context.Canceled) }},
		{"deadline", context.DeadlineExceeded, func() error { return fmt.Errorf("tool timed out: %w", context.DeadlineExceeded) }},
	} {
		t.Run("tool "+tc.name, func(t *testing.T) {
			a := &Agent{Tools: []Tool{{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
				return Result{}, tc.wrap()
			}}}}
			var done ToolDone
			a.RunTools(t.Context(), []fantasy.ToolCall{call("1", "t", `{}`)}, func(ev Event) bool {
				if d, ok := ev.(ToolDone); ok {
					done = d
				}
				return true
			})
			check(t, done.Err, tc.target, fantasy.ErrCanceled)
			if !done.Result.IsError || !strings.Contains(resultText(done.Result), "canceled") {
				t.Fatalf("result %+v", done.Result)
			}
		})
		t.Run("resolve "+tc.name, func(t *testing.T) {
			s := &State{
				Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{{
					Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "1", Name: "ask", Input: jsontext.Value(`{}`)},
				}}}},
				Pending: []fantasy.ToolCall{call("1", "ask", `{}`)},
			}
			err := tc.wrap()
			if err := s.Resolve("1", Result{}, err); err != nil {
				t.Fatal(err)
			}
			res := results(s.Messages, 1)
			want := (&fantasy.Error{Kind: fantasy.ErrCanceled, Cause: err}).Error()
			if len(res) != 1 || !res[0].IsError || resultText(res[0]) != want {
				t.Fatalf("result %+v, want text %q", res, want)
			}
		})
	}
}

func TestRunToolsValidatesTools(t *testing.T) {
	noop := func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil }
	cases := []struct {
		name    string
		tools   []Tool
		request []fantasy.ToolSpec
		want    string
	}{
		{"empty tool name", []Tool{{Name: "", Run: noop}}, nil, "empty name"},
		{"duplicate tool", []Tool{{Name: "x", Run: noop}, {Name: "x", Run: noop}}, nil, `"x"`},
		{"shadow request tool", []Tool{{Name: "x", Run: noop}}, []fantasy.ToolSpec{{Name: "x"}}, `"x"`},
		{"empty request tool name", nil, []fantasy.ToolSpec{{Name: ""}}, "empty name"},
		{"duplicate request tool", nil, []fantasy.ToolSpec{{Name: "y"}, {Name: "y"}}, `"y"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ran := false
			tools := tc.tools
			for i := range tools {
				tools[i].Run = func(context.Context, fantasy.ToolCall) (Result, error) {
					ran = true
					return Text("ok"), nil
				}
			}
			a := &Agent{Tools: tools, Request: fantasy.Request{Tools: tc.request}}
			calls := []fantasy.ToolCall{call("1", "x", `{}`)}
			events := 0
			b, err := a.RunTools(t.Context(), calls, func(Event) bool { events++; return true })
			if err == nil {
				t.Fatal("RunTools accepted invalid tools")
			}
			if !errors.Is(err, fantasy.ErrInvalidRequest) || fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
				t.Fatalf("err %v is not ErrInvalidRequest", err)
			}
			var fe *fantasy.Error
			if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest {
				t.Fatalf("err %v is not *fantasy.Error", err)
			}
			if tc.name == "empty tool name" && !strings.Contains(err.Error(), "empty name") ||
				tc.name != "empty tool name" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v does not contain %q", err, tc.want)
			}
			if ran || events != 0 || len(b.Results) != 0 || len(b.Pending) != 0 {
				t.Fatalf("ran %v events %d batch %+v", ran, events, b)
			}
			s := &State{
				Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{{
					Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "1", Name: "x", Input: jsontext.Value(`{}`)},
				}}}},
				Pending: calls,
			}
			// Applying the batch despite the error must not lose the calls.
			if err := s.Apply(b); err == nil || len(s.Pending) != 1 {
				t.Fatalf("Apply err %v, pending %+v", err, s.Pending)
			}
		})
	}
}
