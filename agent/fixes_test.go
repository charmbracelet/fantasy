package agent

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

func TestNewToolStrictInput(t *testing.T) {
	type requiredIn struct {
		Path  string `json:"path"`
		Limit int    `json:"limit,omitzero"`
	}
	var got requiredIn
	called := 0
	read := NewTool("read", "", func(_ context.Context, in requiredIn) (string, error) {
		called++
		got = in
		return "ok", nil
	})
	run := func(tool Tool, input string) (fantasy.ToolResult, error) {
		c := fantasy.ToolCall{ID: "1", Name: tool.Name, Input: jsontext.Value(input)}
		b := (&Agent{Tools: []Tool{tool}}).RunTools(t.Context(), []fantasy.ToolCall{c}, nil)
		if len(b.Results) != 1 {
			return fantasy.ToolResult{}, fmt.Errorf("results %+v", b.Results)
		}
		return b.Results[0], nil
	}
	direct := func(tool Tool, input string) (Result, error) {
		return tool.Run(t.Context(), fantasy.ToolCall{ID: "1", Name: tool.Name, Input: jsontext.Value(input)})
	}

	t.Run("unknown member names it", func(t *testing.T) {
		res, err := run(read, `{"path":"a","typo":1}`)
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError || !strings.Contains(resultText(res), "typo") || called != 0 {
			t.Fatalf("res %+v called %d", res, called)
		}
	})
	t.Run("null rejected", func(t *testing.T) {
		res, _ := run(read, `null`)
		if !res.IsError || called != 0 {
			t.Fatalf("res %+v called %d", res, called)
		}
		if _, err := direct(read, `null`); err == nil || called != 0 {
			t.Fatalf("direct null err %v called %d", err, called)
		}
	})
	t.Run("non-object rejected", func(t *testing.T) {
		res, _ := run(read, `["x"]`)
		if !res.IsError || called != 0 {
			t.Fatalf("res %+v called %d", res, called)
		}
		if _, err := direct(read, `"x"`); err == nil || called != 0 {
			t.Fatalf("direct non-object err %v called %d", err, called)
		}
	})
	t.Run("empty input with required field rejected", func(t *testing.T) {
		for _, input := range []string{"", "{}"} {
			res, _ := run(read, input)
			if !res.IsError || !strings.Contains(resultText(res), "path") || called != 0 {
				t.Fatalf("input %q: res %+v called %d", input, res, called)
			}
			if _, err := direct(read, input); err == nil || called != 0 {
				t.Fatalf("direct input %q err %v called %d", input, err, called)
			}
		}
	})
	t.Run("valid input", func(t *testing.T) {
		res, _ := run(read, `{"path":"ok"}`)
		if res.IsError || called != 1 || got.Path != "ok" {
			t.Fatalf("res %+v called %d got %+v", res, called, got)
		}
	})
	t.Run("optional input accepts empty", func(t *testing.T) {
		type optionalIn struct {
			N int `json:"n,omitzero"`
		}
		var opt optionalIn
		optCalled := 0
		tool := NewTool("opt", "", func(_ context.Context, in optionalIn) (string, error) {
			optCalled++
			opt = in
			return "ok", nil
		})
		out, err := direct(tool, "")
		if err != nil || out.Parts[0].Text != "ok" || optCalled != 1 || opt.N != 0 {
			t.Fatalf("out %+v err %v called %d opt %+v", out, err, optCalled, opt)
		}
		res, _ := run(tool, "")
		if res.IsError || optCalled != 2 {
			t.Fatalf("res %+v called %d", res, optCalled)
		}
	})
}

func TestEventsAreSnapshots(t *testing.T) {
	m := script(
		turn{text: "assistant one", calls: []fantasy.ToolCall{call("1", "echo", `{"v":1}`)}},
		turn{text: "assistant two"},
	)
	a := &Agent{Model: m, Tools: []Tool{{Name: "echo", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		return Text("tool result"), nil
	}}}}
	s := &State{}
	editedResponse, editedTool := false, false
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		switch ev := ev.(type) {
		case ResponseDone:
			for i := range ev.Response.Message.Parts {
				if ev.Response.Message.Parts[i].Kind == fantasy.PartText {
					ev.Response.Message.Parts[i].Text = "EDITED"
					editedResponse = true
				}
			}
		case ToolDone:
			for i := range ev.Result.Parts {
				ev.Result.Parts[i].Text = "EDITED"
			}
			editedTool = true
		}
	}
	if !editedResponse || !editedTool {
		t.Fatalf("edited response %v tool %v", editedResponse, editedTool)
	}
	if len(s.Messages) != 3 || s.Messages[0].Text() != "assistant one" {
		t.Fatalf("state messages %+v", s.Messages)
	}
	if res := results(s.Messages, 1); len(res) != 1 || resultText(res[0]) != "tool result" {
		t.Fatalf("state result %+v", res)
	}
	reqs := m.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests %d", len(reqs))
	}
	next := reqs[1].Messages
	if len(next) != 2 || next[0].Text() != "assistant one" {
		t.Fatalf("next request messages %+v", next)
	}
	if res := results(next, 1); len(res) != 1 || resultText(res[0]) != "tool result" {
		t.Fatalf("next request result %+v", res)
	}

	t.Run("deep parts", func(t *testing.T) {
		raw := []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{
				Text: "think", Signature: []byte("sig"), Encrypted: []byte("enc"),
			}}},
			{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartFile}},
			{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartFile, File: &fantasy.File{
				MediaType: "text/plain", Data: []byte("data"),
			}}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}
		a := &Agent{Model: script(turn{raw: raw})}
		s := &State{}
		rd, err := a.Step(t.Context(), s, nil)
		if err != nil {
			t.Fatal(err)
		}
		rd.Response.Message.Parts[0].Reasoning.Signature[0] = 'X'
		rd.Response.Message.Parts[0].Reasoning.Encrypted[0] = 'X'
		rd.Response.Message.Parts[1].File.Data[0] = 'Y'
		parts := s.Messages[0].Parts
		if string(parts[0].Reasoning.Signature) != "sig" || string(parts[0].Reasoning.Encrypted) != "enc" || string(parts[1].File.Data) != "data" {
			t.Fatalf("state part mutated: %+v %+v", parts[0].Reasoning, parts[1].File)
		}
	})
}

func TestPanicErrorsWrapErrPanic(t *testing.T) {
	noop := func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil }
	cases := []struct {
		name  string
		tool  string
		value string
		build func() *Agent
	}{
		{"tool", "boom", "kaboom", func() *Agent {
			return &Agent{
				Model: script(turn{calls: []fantasy.ToolCall{call("1", "boom", `{}`)}}),
				Tools: []Tool{{Name: "boom", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
					panic("kaboom")
				}}},
			}
		}},
		{"policy", "view", "policy bug", func() *Agent {
			return &Agent{
				Model: script(turn{calls: []fantasy.ToolCall{call("1", "view", `{}`)}}),
				Tools: []Tool{{Name: "view", Run: noop}},
				Policy: func(context.Context, fantasy.ToolCall) Decision {
					panic("policy bug")
				},
			}
		}},
		{"repair", "view", "repairer bug", func() *Agent {
			return &Agent{
				Model: script(turn{calls: []fantasy.ToolCall{call("1", "view", `{"path":`)}}),
				Tools: []Tool{{Name: "view", Run: noop}},
				Repair: func(context.Context, fantasy.ToolCall, error) (fantasy.ToolCall, bool) {
					panic("repairer bug")
				},
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.build()
			s := &State{}
			var done ToolDone
			for ev, err := range a.Run(t.Context(), s) {
				if err != nil {
					t.Fatal(err)
				}
				if d, ok := ev.(ToolDone); ok {
					done = d
				}
			}
			if !errors.Is(done.Err, ErrPanic) {
				t.Fatalf("err %v does not wrap ErrPanic", done.Err)
			}
			var pe *PanicError
			if !errors.As(done.Err, &pe) || pe.Tool != tc.tool || fmt.Sprint(pe.Value) != tc.value {
				t.Fatalf("panic error %#v", done.Err)
			}
			if !done.Result.IsError || !strings.Contains(resultText(done.Result), tc.value) || !strings.Contains(resultText(done.Result), tc.tool) {
				t.Fatalf("result %+v", done.Result)
			}
		})
	}
}

type testOption struct{ N int }

func (testOption) API() string { return "test" }

func TestRequestIsPerRunTemplate(t *testing.T) {
	baseHeader := http.Header{"X-Test": {"base"}}
	baseExtra := map[string]jsontext.Value{"k": jsontext.Value(`1`)}
	baseOpts := []fantasy.Option{testOption{N: 1}}
	inner := script(turn{text: "hi"})
	var during *fantasy.Request
	model := fantasy.ModelFunc(func(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		during = req
		req.Header.Set("X-Test", "mutated")
		req.Header.Add("X-Added", "x")
		req.Extra["k"] = jsontext.Value(`9`)
		req.Extra["added"] = jsontext.Value(`9`)
		req.Options[0] = testOption{N: 7}
		return inner.Stream(ctx, req)
	})
	a := &Agent{
		Model:   model,
		Tools:   []Tool{{Name: "t"}},
		Request: fantasy.Request{Header: baseHeader, Extra: baseExtra, Options: baseOpts},
	}
	s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
	r1 := a.NextRequest(s)
	r1.Header.Set("X-Test", "changed")
	r1.Extra["k"] = jsontext.Value(`2`)
	r1.Extra["new"] = jsontext.Value(`3`)
	r1.Options[0] = testOption{N: 99}
	r2 := a.NextRequest(s)
	for name, r := range map[string]*fantasy.Request{"template": &a.Request, "second": r2} {
		if r.Header.Get("X-Test") != "base" || r.Header.Get("X-Added") != "" ||
			string(r.Extra["k"]) != `1` || r.Extra["new"] != nil ||
			len(r.Options) != 1 || r.Options[0].(testOption).N != 1 {
			t.Fatalf("%s request was shared: header %v extra %v options %v", name, r.Header, r.Extra, r.Options)
		}
	}
	for _, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if during == nil {
		t.Fatal("model did not run")
	}
	if a.Request.Header.Get("X-Test") != "base" || a.Request.Header.Get("X-Added") != "" ||
		string(a.Request.Extra["k"]) != `1` || a.Request.Extra["added"] != nil ||
		a.Request.Options[0].(testOption).N != 1 {
		t.Fatalf("template mutated during run: %+v", a.Request)
	}
}

func TestBusyGuard(t *testing.T) {
	t.Run("step during run", func(t *testing.T) {
		a := &Agent{Model: script(turn{text: "hi"})}
		s := &State{}
		var stepErr error
		checked := false
		for _, err := range a.Run(t.Context(), s) {
			if err != nil {
				t.Fatal(err)
			}
			if !checked {
				checked = true
				_, stepErr = a.Step(t.Context(), s, nil)
			}
		}
		if !checked {
			t.Fatal("run yielded no events")
		}
		if !errors.Is(stepErr, ErrBusy) {
			t.Fatalf("Step during Run: %v", stepErr)
		}
	})
	t.Run("concurrent run", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		block := Tool{Name: "block", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
			close(started)
			<-release
			return Text("ok"), nil
		}}
		a := &Agent{
			Model: script(turn{calls: []fantasy.ToolCall{call("1", "block", `{}`)}}),
			Tools: []Tool{block},
		}
		s := &State{}
		done := make(chan error, 1)
		go func() {
			for _, err := range a.Run(context.Background(), s) {
				if err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		<-started
		var runErr error
		for _, err := range a.Run(context.Background(), s) {
			if err != nil {
				runErr = err
			}
		}
		if !errors.Is(runErr, ErrBusy) {
			t.Fatalf("concurrent Run: %v", runErr)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
	t.Run("panic releases busy", func(t *testing.T) {
		a := &Agent{Model: script(turn{text: "hi"})}
		s := &State{}
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("expected panic")
				}
			}()
			for range a.Run(t.Context(), s) {
				panic("yield bug")
			}
		}()
		for _, err := range a.Run(t.Context(), s) {
			if err != nil {
				t.Fatalf("Run after panic: %v", err)
			}
		}
	})
	t.Run("json unchanged", func(t *testing.T) {
		data, err := json.Marshal(&State{Messages: []fantasy.Message{fantasy.User("hi")}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "busy") {
			t.Fatalf("busy leaked into JSON: %s", data)
		}
		var reloaded State
		if err := json.Unmarshal(data, &reloaded); err != nil {
			t.Fatal(err)
		}
		a := &Agent{Model: script(turn{text: "hi"})}
		for _, err := range a.Run(t.Context(), &reloaded) {
			if err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestToolNameValidation(t *testing.T) {
	noop := func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil }
	cases := []struct {
		name    string
		tools   []Tool
		request []fantasy.ToolSpec
		want    string
	}{
		{"empty name", []Tool{{Name: "", Run: noop}}, nil, "empty name"},
		{"duplicate", []Tool{{Name: "x", Run: noop}, {Name: "x", Run: noop}}, nil, `"x"`},
		{"shadow request tool", []Tool{{Name: "x", Run: noop}}, []fantasy.ToolSpec{{Name: "x"}}, `"x"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := script(turn{text: "should not run"})
			a := &Agent{Model: m, Tools: tc.tools, Request: fantasy.Request{Tools: tc.request}}
			check := func(what string, err error) {
				t.Helper()
				if !errors.Is(err, fantasy.ErrInvalidRequest) || fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
					t.Fatalf("%s err %v is not ErrInvalidRequest", what, err)
				}
				var fe *fantasy.Error
				if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest {
					t.Fatalf("%s err %v is not *fantasy.Error", what, err)
				}
				if tc.name == "empty name" && !strings.Contains(err.Error(), "empty name") {
					t.Fatalf("%s err %v", what, err)
				}
				if tc.name != "empty name" && !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("%s err %v does not name %s", what, err, tc.want)
				}
			}
			var runErr error
			for _, err := range a.Run(t.Context(), &State{}) {
				if err != nil {
					runErr = err
				}
			}
			check("Run", runErr)
			s := &State{}
			_, stepErr := a.Step(t.Context(), s, nil)
			check("Step", stepErr)
			if len(m.requests()) != 0 || len(s.Messages) != 0 {
				t.Fatalf("invalid tools still called model: requests %d messages %d", len(m.requests()), len(s.Messages))
			}
		})
	}
}

func TestHaltAnyVerdictAndStepDone(t *testing.T) {
	cases := []struct {
		name    string
		tool    func() Tool
		policy  func(context.Context, fantasy.ToolCall) Decision
		wantErr bool
	}{
		{"policy allow halt", func() Tool {
			return Tool{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil }}
		}, func(context.Context, fantasy.ToolCall) Decision { return Decision{Verdict: Allow, Halt: true} }, false},
		{"policy deny halt", func() Tool {
			return Tool{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
				t.Error("denied tool ran")
				return Result{}, nil
			}}
		}, func(context.Context, fantasy.ToolCall) Decision {
			return Decision{Verdict: Deny, Reason: "no", Halt: true}
		}, true},
		{"tool halt", func() Tool {
			return Tool{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
				return Result{}, fmt.Errorf("stop: %w", ErrHalt)
			}}
		}, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := script(turn{calls: []fantasy.ToolCall{call("1", "t", `{}`)}}, turn{text: "must not run"})
			a := &Agent{Model: m, Tools: []Tool{tc.tool()}, Policy: tc.policy}
			s := &State{}
			var stepDone *StepDone
			for ev, err := range a.Run(t.Context(), s) {
				if err != nil {
					t.Fatal(err)
				}
				if sd, ok := ev.(StepDone); ok {
					cp := sd
					stepDone = &cp
				}
			}
			if stepDone == nil || !stepDone.Halt {
				t.Fatalf("StepDone %+v, want Halt true", stepDone)
			}
			if len(m.requests()) != 1 {
				t.Fatalf("model calls %d, want 1", len(m.requests()))
			}
			res := results(s.Messages, 1)
			if len(res) != 1 || res[0].IsError != tc.wantErr {
				t.Fatalf("results %+v, wantErr %v", res, tc.wantErr)
			}
		})
	}
}

func TestPauseRerunsPolicy(t *testing.T) {
	policies := 0
	a := &Agent{
		Model: script(turn{calls: []fantasy.ToolCall{call("1", "ask", `{}`)}}),
		Tools: []Tool{{Name: "ask"}},
		Policy: func(context.Context, fantasy.ToolCall) Decision {
			policies++
			if policies == 1 {
				return Decision{Verdict: Defer}
			}
			return Decision{Verdict: Allow}
		},
	}
	s := &State{}
	var pending int
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if sd, ok := ev.(StepDone); ok {
			pending = len(sd.Pending)
		}
	}
	if pending != 1 || len(s.Pending) != 1 || policies != 1 {
		t.Fatalf("after pause: step pending %d state pending %d policies %d", pending, len(s.Pending), policies)
	}
	for _, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if policies != 2 || len(s.Pending) != 1 {
		t.Fatalf("resume: policies %d pending %d", policies, len(s.Pending))
	}
}

func TestWithNilRun(t *testing.T) {
	called := false
	mw := func(next RunFunc) RunFunc {
		return func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
			called = true
			return next(ctx, c)
		}
	}
	tool := Tool{Name: "ask"}.With(mw)
	if tool.Run != nil || tool.Name != "ask" {
		t.Fatalf("With wrapped nil Run: %+v", tool)
	}
	a := &Agent{
		Model: script(turn{calls: []fantasy.ToolCall{call("1", "ask", `{}`)}}),
		Tools: []Tool{tool},
	}
	s := &State{}
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := ev.(ToolDone); ok {
			t.Fatalf("pending tool produced ToolDone %+v", d)
		}
	}
	if called || len(s.Pending) != 1 || len(s.Messages) != 1 {
		t.Fatalf("called %v pending %v messages %d", called, s.Pending, len(s.Messages))
	}
}

func TestCanceledTypedError(t *testing.T) {
	check := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("nil error")
		}
		if !errors.Is(err, fantasy.ErrCanceled) || fantasy.KindOf(err) != fantasy.ErrCanceled || !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v: Is ErrCanceled %v KindOf %v Is context.Canceled %v",
				err, errors.Is(err, fantasy.ErrCanceled), fantasy.KindOf(err), errors.Is(err, context.Canceled))
		}
		var fe *fantasy.Error
		if !errors.As(err, &fe) || fe.Kind != fantasy.ErrCanceled {
			t.Fatalf("err %v is not *fantasy.Error{ErrCanceled}", err)
		}
	}
	t.Run("run with canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		a := &Agent{Model: script(turn{text: "hi"})}
		var got error
		for _, err := range a.Run(ctx, &State{}) {
			if err != nil {
				got = err
			}
		}
		check(t, got)
	})
	t.Run("run after tools when ctx ends", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		tool := Tool{Name: "use", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
			cancel()
			return Text("ok"), nil
		}}
		a := &Agent{
			Model: script(turn{calls: []fantasy.ToolCall{call("1", "use", `{}`)}}),
			Tools: []Tool{tool},
		}
		var got error
		for _, err := range a.Run(ctx, &State{}) {
			if err != nil {
				got = err
			}
		}
		check(t, got)
	})
	t.Run("tool done error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		a := &Agent{Tools: []Tool{{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
			t.Error("tool ran")
			return Result{}, nil
		}}}}
		var done ToolDone
		a.RunTools(ctx, []fantasy.ToolCall{call("1", "t", `{}`)}, func(ev Event) bool {
			if d, ok := ev.(ToolDone); ok {
				done = d
			}
			return true
		})
		check(t, done.Err)
	})
}

func TestPolicyInputRewriteRecorded(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		name := "one call"
		if parallel {
			name = "two calls"
		}
		t.Run(name, func(t *testing.T) {
			calls := []fantasy.ToolCall{call("1", "t", `{"v":"a"}`)}
			if parallel {
				calls = append(calls, call("2", "t", `{"v":"b"}`))
			}
			m := script(turn{calls: calls}, turn{text: "done"})
			a := &Agent{
				Model: m,
				Tools: []Tool{{Name: "t", Parallel: parallel, Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
					return Text("ran " + string(c.Input)), nil
				}}},
				Policy: func(_ context.Context, c fantasy.ToolCall) Decision {
					if c.ID == "1" {
						return Decision{Verdict: Allow, Input: jsontext.Value(`{"v":"new"}`)}
					}
					return Decision{Verdict: Allow}
				},
			}
			s := &State{}
			for _, err := range a.Run(t.Context(), s) {
				if err != nil {
					t.Fatal(err)
				}
			}
			history := s.Messages[0].ToolCalls()
			if len(history) != len(calls) || string(history[0].Input) != `{"v":"new"}` {
				t.Fatalf("history %+v", history)
			}
			if parallel && string(history[1].Input) != `{"v":"b"}` {
				t.Fatalf("unrewritten call history %+v", history[1])
			}
			res := results(s.Messages, 1)
			if len(res) != len(calls) || resultText(res[0]) != `ran {"v":"new"}` {
				t.Fatalf("results %+v", res)
			}
			reqs := m.requests()
			if len(reqs) != 2 {
				t.Fatalf("requests %d", len(reqs))
			}
			nextCalls := reqs[1].Messages[0].ToolCalls()
			if len(nextCalls) != len(calls) || string(nextCalls[0].Input) != `{"v":"new"}` {
				t.Fatalf("next request history %+v", nextCalls)
			}
		})
	}
}
