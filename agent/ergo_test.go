package agent

import (
	"context"
	"errors"
	"testing"

	"charm.land/fantasy/v2"
)

type rawPathIn struct {
	Path string `json:"path"`
}

// CallFromContext is available in NewTool handlers, wrapped tools and
// plain Tool handlers under Agent.Run / RunTools, with the raw input and
// call ID the tool actually ran with.
func TestCallFromContext(t *testing.T) {
	const raw = `{"path": "a.go"}`
	seen := map[string]fantasy.ToolCall{}
	read := NewTool("read", "read a file", func(ctx context.Context, in rawPathIn) (string, error) {
		c, ok := CallFromContext(ctx)
		if !ok {
			t.Error("NewTool handler: no call in ctx")
		}
		seen["newtool"] = c
		if string(c.Input) != raw || c.ID == "" || c.Name != "read" {
			t.Errorf("NewTool call %+v", c)
		}
		return "read " + in.Path, nil
	})
	var mwSaw fantasy.ToolCall
	read = read.With(func(next RunFunc) RunFunc {
		return func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
			got, ok := CallFromContext(ctx)
			if !ok {
				t.Error("middleware: no call in ctx")
			}
			mwSaw = got
			return next(ctx, c)
		}
	})
	plain := Tool{Name: "plain", Run: func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
		got, ok := CallFromContext(ctx)
		if !ok {
			t.Error("plain tool: no call in ctx")
		}
		seen["plain"] = got
		return Text("plain ok"), nil
	}}
	m := script(turn{calls: []fantasy.ToolCall{
		call("c1", "read", raw),
		call("c2", "plain", `{"n":1}`),
	}}, turn{text: "done"})
	a := &Agent{Model: m, Tools: []Tool{read, plain}}
	s := &State{}
	for _, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := seen["newtool"]; got.ID != "c1" || string(got.Input) != raw || mwSaw.ID != "c1" || string(mwSaw.Input) != raw {
		t.Errorf("handler saw %+v, middleware saw %+v", got, mwSaw)
	}
	if got := seen["plain"]; got.ID != "c2" || string(got.Input) != `{"n":1}` {
		t.Errorf("plain tool saw %+v", got)
	}
	res := results(s.Messages, 1)
	if len(res) != 2 || res[0].IsError || resultText(res[0]) != "read a.go" || res[1].IsError || resultText(res[1]) != "plain ok" {
		t.Fatalf("results %+v", res)
	}

	// Direct tool.Run outside an agent: NewTool injects the call itself, so
	// its handler still sees ID and raw input, and a wrapped middleware
	// outside the handler does not break decode.
	direct := NewTool("direct", "direct tool", func(ctx context.Context, in rawPathIn) (Result, error) {
		c, ok := CallFromContext(ctx)
		if !ok {
			t.Error("direct NewTool: no call in ctx")
		}
		return Result{Parts: []fantasy.Part{fantasy.TextPart(c.ID + ":" + string(c.Input))}}, nil
	})
	r, err := direct.Run(t.Context(), call("d1", "direct", raw))
	if err != nil || resultText(toolResult(call("d1", "direct", raw), r, nil)) != `d1:`+raw {
		t.Fatalf("direct run: %+v, %v", r, err)
	}
	if c, ok := CallFromContext(t.Context()); ok || c.ID != "" {
		t.Fatalf("background ctx has a call: %+v", c)
	}

	// A Policy rewrite is what the tool and CallFromContext see.
	rewritten := Tool{Name: "rw", Run: func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
		c, ok := CallFromContext(ctx)
		if !ok {
			t.Error("rewritten: no call in ctx")
		}
		return Text(string(c.Input)), nil
	}}
	b := (&Agent{
		Model: script(turn{calls: []fantasy.ToolCall{call("r1", "rw", `{"path":"a"}`)}}),
		Tools: []Tool{rewritten},
		Policy: func(context.Context, fantasy.ToolCall) Decision {
			return Decision{Verdict: Allow, Input: []byte(`{"path":"b"}`)}
		},
	}).RunTools(t.Context(), []fantasy.ToolCall{call("r1", "rw", `{"path":"a"}`)}, nil)
	if len(b.Results) != 1 || resultText(b.Results[0]) != `{"path":"b"}` {
		t.Fatalf("rewritten call: %+v", b.Results)
	}
}

// Result.Halt ends the run after the step as a successful tool result
// (IsError false), like ErrHalt does for errors.
func TestResultHalt(t *testing.T) {
	stop := Tool{Name: "stop", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		return Result{Parts: []fantasy.Part{fantasy.TextPart("stopped here")}, Halt: true}, nil
	}}
	after := Tool{Name: "after", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		return Text("after ok"), nil
	}}
	m := script(
		turn{calls: []fantasy.ToolCall{call("1", "stop", `{}`), call("2", "after", `{}`)}},
		turn{text: "should not run"},
	)
	a := &Agent{Model: m, Tools: []Tool{stop, after}}
	s := &State{}
	var done []ToolDone
	var stepDone []StepDone
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		switch ev := ev.(type) {
		case ToolDone:
			done = append(done, ev)
		case StepDone:
			stepDone = append(stepDone, ev)
		}
	}
	if len(m.requests()) != 1 || len(stepDone) != 1 || !stepDone[0].Halt {
		t.Fatalf("requests %d, StepDone %+v", len(m.requests()), stepDone)
	}
	if len(done) != 2 || done[0].Err != nil || done[0].Result.IsError || resultText(done[0].Result) != "stopped here" {
		t.Fatalf("halting tool done %+v", done)
	}
	// Another call in the same batch is not canceled by Result.Halt.
	if done[1].Err != nil || done[1].Result.IsError || resultText(done[1].Result) != "after ok" {
		t.Fatalf("other tool done %+v", done[1])
	}
	res := results(s.Messages, 1)
	if len(res) != 2 || res[0].IsError || resultText(res[0]) != "stopped here" || res[1].IsError || resultText(res[1]) != "after ok" {
		t.Fatalf("history results %+v", res)
	}

	// RunTools reports Halt on the Batch, with the result still successful.
	b := a.RunTools(t.Context(), []fantasy.ToolCall{call("3", "stop", `{}`)}, nil)
	if !b.Halt || len(b.Results) != 1 || b.Results[0].IsError || resultText(b.Results[0]) != "stopped here" {
		t.Fatalf("batch %+v", b)
	}
	b = a.RunTools(t.Context(), []fantasy.ToolCall{call("4", "after", `{}`)}, nil)
	if b.Halt || len(b.Results) != 1 || b.Results[0].IsError {
		t.Fatalf("non-halting batch %+v", b)
	}

	// An error still makes IsError true; Halt is honored alongside it.
	failHalt := &Agent{Tools: []Tool{{Name: "boom", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		return Result{Halt: true}, errors.New("boom")
	}}}}
	b = failHalt.RunTools(t.Context(), []fantasy.ToolCall{call("5", "boom", `{}`)}, nil)
	if !b.Halt || len(b.Results) != 1 || !b.Results[0].IsError || resultText(b.Results[0]) != "boom" {
		t.Fatalf("error+h separation batch %+v", b)
	}
}

// Tool.Meta is app owned: With preserves it and Spec never carries it.
func TestToolMeta(t *testing.T) {
	meta := struct{ Server string }{Server: "mcp://files"}
	tool := NewTool("read", "read a file", func(context.Context, rawPathIn) (string, error) { return "ok", nil })
	tool.Meta = meta
	spec := tool.Spec()
	if spec.Name != "read" || spec.Description != "read a file" || string(spec.Schema) != string(tool.Schema) || spec.Cache != nil || spec.Extra != nil {
		t.Fatalf("Spec %+v", spec)
	}
	// With applies middleware to Run and keeps Meta (and every other
	// field) intact.
	wrapped := tool.With(func(next RunFunc) RunFunc {
		return func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
			r, err := next(ctx, c)
			r.Parts = append(r.Parts, fantasy.TextPart(" wrapped"))
			return r, err
		}
	})
	if wrapped.Meta != meta || wrapped.Name != tool.Name || wrapped.Description != tool.Description || string(wrapped.Schema) != string(tool.Schema) {
		t.Fatalf("With changed fields: %+v", wrapped)
	}
	if wrapped.Spec().Name != spec.Name || string(wrapped.Spec().Schema) != string(spec.Schema) {
		t.Fatalf("Wrapped Spec %+v", wrapped.Spec())
	}
	r, err := wrapped.Run(t.Context(), call("1", "read", `{"path":"a"}`))
	if err != nil || resultText(toolResult(call("1", "read", `{"path":"a"}`), r, nil)) != "ok wrapped" {
		t.Fatalf("wrapped run %+v, %v", r, err)
	}
	// A tool with no Run has no function to wrap, but With still keeps Meta.
	pending := Tool{Name: "pending", Meta: meta}
	if got := pending.With(func(next RunFunc) RunFunc { return next }); got.Meta != meta || got.Run != nil {
		t.Fatalf("pending With %+v", got)
	}
	// A run through the agent only sends Spec fields to the model.
	m := script(turn{calls: []fantasy.ToolCall{call("1", "read", `{"path":"a"}`)}}, turn{text: "done"})
	a := &Agent{Model: m, Tools: []Tool{wrapped}}
	for _, err := range a.Run(t.Context(), &State{}) {
		if err != nil {
			t.Fatal(err)
		}
	}
	tools := m.requests()[0].Tools
	if len(tools) != 1 || tools[0].Name != "read" || string(tools[0].Schema) != string(tool.Schema) {
		t.Fatalf("request tools %+v", tools)
	}
}
