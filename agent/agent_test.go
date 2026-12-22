package agent

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

type pathIn struct {
	Path string `json:"path"`
}

func TestToolExecution(t *testing.T) {
	var inFlight, peakPar, serialRunning, arrived atomic.Int32
	bothIn := make(chan struct{}) // closed once both parallel reads are running
	var mu sync.Mutex
	var serialOrder []string
	read := NewTool("read", "read a file", func(ctx context.Context, in pathIn) (string, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peakPar.Load(); n > p && !peakPar.CompareAndSwap(p, n); p = peakPar.Load() {
		}
		// A barrier, not a sleep: each read waits until the other is
		// inside too, so they overlap if and only if the agent runs them
		// together. A serial agent fails after the timeout, not by luck.
		if arrived.Add(1) == 2 {
			close(bothIn)
		}
		select {
		case <-bothIn:
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			t.Error("the other parallel read never started")
		}
		return "contents of " + in.Path, nil
	})
	read.Parallel = true

	edit := NewTool("edit", "edit a file", func(ctx context.Context, in pathIn) (Result, error) {
		if serialRunning.Add(1) != 1 {
			t.Error("two serial tools overlapped")
		}
		defer serialRunning.Add(-1)
		mu.Lock()
		serialOrder = append(serialOrder, in.Path)
		mu.Unlock()
		if err := Confirm(ctx, "diff for "+in.Path); err != nil {
			return Result{}, err
		}
		runtime.Gosched() // a moment for an overlapping serial tool to show
		return Result{Parts: []fantasy.Part{fantasy.TextPart("edited " + in.Path)}, Meta: in.Path}, nil
	})

	capped := func(next RunFunc) RunFunc {
		return func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
			r, err := next(ctx, c)
			if len(r.Parts) == 1 && len(r.Parts[0].Text) > 12 {
				r.Parts[0].Text = r.Parts[0].Text[:12] + "…"
			}
			return r, err
		}
	}

	model := script(turn{text: "working", usage: fantasy.Usage{InputTokens: 10, OutputTokens: 2}, calls: []fantasy.ToolCall{
		call("1", "read", `{"path":"a.go"}`),
		call("2", "edit", `{"path":"a.go"}`),
		call("3", "read", `{"path":"b.go"}`),
		call("4", "edit", `{"path":"b.go"}`),
		call("5", "deploy", `{}`),
		call("6", "nope", `{}`),
	}}, turn{text: "all done", usage: fantasy.Usage{InputTokens: 20, OutputTokens: 3}})

	var confirmed []any // Confirm runs in tool goroutines, but serial ones never overlap
	a := &Agent{
		Model:   model,
		Request: fantasy.Request{Model: "m", System: []fantasy.Part{fantasy.TextPart("be brief")}},
		Tools: []Tool{read.With(capped), edit, {Name: "deploy", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
			t.Error("deferred tool ran")
			return Result{}, nil
		}}},
		Policy: func(ctx context.Context, c fantasy.ToolCall) Decision {
			if c.Name == "deploy" {
				return Decision{Verdict: Defer}
			}
			return Decision{Verdict: Allow}
		},
		Confirm: func(ctx context.Context, c fantasy.ToolCall, req any) error {
			confirmed = append(confirmed, req)
			return nil
		},
	}

	s := &State{}
	var kinds []string
	var running, waiting int
	done := map[string]ToolDone{}
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, fmt.Sprintf("%T", ev))
		switch ev := ev.(type) {
		case ToolRunning:
			running++
		case ToolWaiting:
			waiting++
			if !strings.HasPrefix(ev.Request.(string), "diff for") {
				t.Errorf("waiting request %v", ev.Request)
			}
		case ToolDone:
			done[ev.Call.ID] = ev
		case StepDone:
			if len(ev.Pending) != 1 || ev.Pending[0].ID != "5" {
				t.Fatalf("want call 5 pending, got %v", ev.Pending)
			}
			if ev.Response.Text() != "working" || ev.Response.Usage.InputTokens != 10 {
				t.Errorf("step response %+v", ev.Response)
			}
		}
	}
	t.Logf("events: %v", kinds)

	if peakPar.Load() != 2 {
		t.Errorf("parallel reads overlapped %d at most, want 2", peakPar.Load())
	}
	if fmt.Sprint(serialOrder) != "[a.go b.go]" {
		t.Errorf("serial order %v", serialOrder)
	}
	if len(confirmed) != 2 || waiting != 2 || running != 6 { // 4 dispatched + 2 after confirm
		t.Errorf("confirmed %v, waiting %d, running %d", confirmed, waiting, running)
	}
	if string(done["1"].Call.Input) != `{"path":"a.go"}` || done["2"].Meta != "a.go" {
		t.Errorf("ToolDone lost input or meta: %+v %+v", done["1"], done["2"])
	}
	if done["6"].Err == nil || !done["6"].Result.IsError {
		t.Errorf("unknown tool: %+v", done["6"])
	}
	if len(s.Pending) != 1 || s.Pending[0].ID != "5" || len(s.Resolved) != 5 {
		t.Fatalf("pending %v resolved %v", s.Pending, s.Resolved)
	}

	// Persist and reload: State is plain data.
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	s = &State{}
	if err := json.Unmarshal(data, s); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve("5", Text("deployed"), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve("5", Text("again"), nil); err == nil {
		t.Error("resolving twice should fail")
	}
	var final string
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if sd, ok := ev.(StepDone); ok {
			final = sd.Response.Text()
		}
	}
	if final != "all done" {
		t.Errorf("final text %q", final)
	}
	if len(s.Messages) != 3 {
		t.Fatalf("messages %d", len(s.Messages))
	}
	res := results(s.Messages, 1)
	var ids []string
	for _, r := range res {
		ids = append(ids, r.CallID)
	}
	if fmt.Sprint(ids) != "[1 2 3 4 5 6]" {
		t.Errorf("tool message order %v", ids)
	}
	if resultText(res[0]) != "contents of …" || resultText(res[4]) != "deployed" || !res[5].IsError || res[1].IsError {
		t.Errorf("results %+v", res)
	}
	if s.Usage != (fantasy.Usage{InputTokens: 30, OutputTokens: 5}) {
		t.Errorf("usage %+v", s.Usage)
	}
	reqs := model.requests()
	if len(reqs) != 2 || len(reqs[1].Messages) != 2 || reqs[1].Model != "m" || len(reqs[0].Tools) != 3 {
		t.Errorf("requests %+v", reqs)
	}
}

func TestBreakCancelsAndAnswersEveryCall(t *testing.T) {
	slow := Tool{Name: "slow", Parallel: true, Run: func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}
	serial := Tool{Name: "serial", Run: func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}
	for _, at := range []string{"ToolStart", "ToolRunning"} {
		t.Run(at, func(t *testing.T) {
			a := &Agent{
				Model: script(turn{usage: fantasy.Usage{OutputTokens: 7}, calls: []fantasy.ToolCall{
					call("1", "slow", `{}`), call("2", "slow", `{}`), call("3", "serial", `{}`), call("4", "serial", `{}`),
				}}),
				Tools:       []Tool{slow, serial},
				MaxParallel: 1,
			}
			s := &State{}
			for ev := range a.Run(t.Context(), s) {
				if fmt.Sprintf("%T", ev) == "agent."+at {
					break // the user hit esc
				}
			}
			if len(s.Messages) != 2 || len(s.Pending) != 0 {
				t.Fatalf("messages %d pending %v", len(s.Messages), s.Pending)
			}
			res := results(s.Messages, 1)
			if len(res) != 4 {
				t.Fatalf("want 4 results after cancel, got %+v", res)
			}
			for _, r := range res {
				if !r.IsError {
					t.Errorf("call %s: %+v", r.CallID, r)
				}
			}
			if s.Usage.OutputTokens != 7 {
				t.Errorf("usage lost on break: %+v", s.Usage)
			}
		})
	}
}

func TestHaltAndDeny(t *testing.T) {
	stop := Tool{Name: "stop", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		return Result{}, fmt.Errorf("hook said stop: %w", ErrHalt)
	}}
	edit := Tool{Name: "edit", Run: func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
		if err := Confirm(ctx, "diff"); err != nil {
			return Result{}, err
		}
		return Text("edited"), nil
	}}
	rm := Tool{Name: "rm", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		t.Error("denied tool ran")
		return Result{}, nil
	}}
	cases := []struct {
		name  string
		calls []fantasy.ToolCall
		check func(t *testing.T, res []fantasy.ToolResult, done map[string]ToolDone)
	}{
		{"confirm denied, tool halts", []fantasy.ToolCall{call("1", "edit", `{}`), call("2", "stop", `{}`)}, func(t *testing.T, res []fantasy.ToolResult, done map[string]ToolDone) {
			if resultText(res[0]) != "permission denied" || !res[0].IsError || !errors.Is(done["1"].Err, ErrDenied) {
				t.Errorf("deny: %+v", res[0])
			}
			if resultText(res[1]) != "hook said stop: halted" || !errors.Is(done["2"].Err, ErrHalt) {
				t.Errorf("halt: %+v", res[1])
			}
		}},
		{"policy denies and halts", []fantasy.ToolCall{call("1", "rm", `{"path":"/"}`)}, func(t *testing.T, res []fantasy.ToolResult, done map[string]ToolDone) {
			if resultText(res[0]) != "no deleting root" || !errors.Is(done["1"].Err, ErrDenied) || !errors.Is(done["1"].Err, ErrHalt) {
				t.Errorf("policy deny: %+v %v", res[0], done["1"].Err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &Agent{
				Model:   script(turn{calls: tc.calls}, turn{calls: []fantasy.ToolCall{call("9", "edit", `{}`)}}),
				Tools:   []Tool{edit, stop, rm},
				Confirm: func(context.Context, fantasy.ToolCall, any) error { return ErrDenied },
				Policy: func(ctx context.Context, c fantasy.ToolCall) Decision {
					if c.Name == "rm" {
						return Decision{Verdict: Deny, Reason: "no deleting root", Halt: true}
					}
					return Decision{Verdict: Allow}
				},
			}
			s := &State{}
			steps := 0
			done := map[string]ToolDone{}
			for ev, err := range a.Run(t.Context(), s) {
				if err != nil {
					t.Fatal(err)
				}
				switch ev := ev.(type) {
				case StepDone:
					steps++
				case ToolDone:
					done[ev.Call.ID] = ev
				}
			}
			if steps != 1 || len(s.Messages) != 2 {
				t.Errorf("halt should end after one step, got %d steps, %d messages", steps, len(s.Messages))
			}
			tc.check(t, results(s.Messages, 1), done)
		})
	}
}

func TestTruncationGuard(t *testing.T) {
	cases := []struct {
		name string
		turn turn
		ran  bool
	}{
		{"tool_calls", turn{calls: []fantasy.ToolCall{call("1", "t", `{}`)}}, true},
		{"stop with complete calls", turn{finish: fantasy.FinishStop, calls: []fantasy.ToolCall{call("1", "t", `{}`)}}, true},
		{"stop with empty input", turn{finish: fantasy.FinishStop, calls: []fantasy.ToolCall{call("1", "t", ``)}}, true},
		{"stop with invalid input", turn{finish: fantasy.FinishStop, calls: []fantasy.ToolCall{call("1", "t", `{"a":`)}}, false},
		{"tool_calls with unfinished call", turn{openLast: true, calls: []fantasy.ToolCall{call("1", "t", `{}`), call("2", "t", `{"a`)}}, false},
		{"length", turn{finish: fantasy.FinishLength, calls: []fantasy.ToolCall{call("1", "t", `{}`)}}, false},
		{"content_filter", turn{finish: fantasy.FinishContentFilter, calls: []fantasy.ToolCall{call("1", "t", `{}`)}}, false},
		{"unknown", turn{finish: fantasy.FinishUnknown, calls: []fantasy.ToolCall{call("1", "t", `{}`)}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ran atomic.Bool
			m := script(tc.turn)
			a := &Agent{Model: m, Tools: []Tool{{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
				ran.Store(true)
				return Text("ok"), nil
			}}}}
			s := &State{}
			calls, done := 0, 0
			for ev, err := range a.Run(t.Context(), s) {
				if err != nil {
					t.Fatal(err)
				}
				switch ev := ev.(type) {
				case ToolStart:
					calls++
				case ToolDone:
					done++
					if !tc.ran && !errors.Is(ev.Err, ErrTruncated) {
						t.Errorf("err %v", ev.Err)
					}
				}
			}
			if ran.Load() != tc.ran {
				t.Fatalf("ran = %v, want %v", ran.Load(), tc.ran)
			}
			if calls != done || calls == 0 {
				t.Errorf("%d ToolStart events, %d ToolDone", calls, done)
			}
			wantModelCalls := 1
			if tc.ran {
				wantModelCalls = 2
			}
			if n := len(m.requests()); n != wantModelCalls {
				t.Errorf("model calls %d, want %d", n, wantModelCalls)
			}
			res := results(s.Messages, 1)
			if !tc.ran && (!res[0].IsError || !strings.Contains(resultText(res[0]), "cut off")) {
				t.Errorf("truncated result %+v", res)
			}
		})
	}
}

func TestDuplicateIDs(t *testing.T) {
	echo := Tool{Name: "echo", Parallel: true, Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
		return Text(string(c.Input)), nil
	}}
	a := &Agent{Model: script(turn{calls: []fantasy.ToolCall{
		call("a", "echo", `{"n":1}`), call("a", "echo", `{"n":2}`), call("", "echo", `{"n":3}`), call("a_1", "echo", `{"n":4}`),
	}}), Tools: []Tool{echo}}
	s := &State{}
	var deltaIDs []string
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := ev.(ToolInputDelta); ok {
			deltaIDs = append(deltaIDs, d.CallID)
		}
	}
	var callIDs []string
	for _, c := range s.Messages[0].ToolCalls() {
		callIDs = append(callIDs, c.ID)
	}
	want := "[a a_1 call_1 a_1_1]"
	if fmt.Sprint(callIDs) != want || fmt.Sprint(deltaIDs) != want {
		t.Fatalf("call ids %v, delta ids %v, want %s", callIDs, deltaIDs, want)
	}
	for i, r := range results(s.Messages, 1) {
		if r.CallID != callIDs[i] || resultText(r) != fmt.Sprintf(`{"n":%d}`, i+1) {
			t.Errorf("result %d: %+v", i, r)
		}
	}
}

func TestBadCalls(t *testing.T) {
	typed := NewTool("typed", "", func(_ context.Context, in pathIn) (string, error) { return in.Path, nil })
	a := &Agent{Model: script(turn{calls: []fantasy.ToolCall{
		call("1", "missing", `{}`),
		call("2", "typed", `{"path":`),
		call("3", "typed", `{"path":7}`),
		call("4", "typed", `{"path":"ok"}`),
		call("5", "boom", `{}`),
	}}), Tools: []Tool{typed, {Name: "boom", Run: func(context.Context, fantasy.ToolCall) (Result, error) { panic("kaboom") }}}}
	s := &State{}
	for _, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
	}
	res := results(s.Messages, 1)
	want := []struct {
		isErr bool
		text  string
	}{{true, `unknown tool "missing"`}, {true, "not valid JSON"}, {true, "invalid input"}, {false, "ok"}, {true, "panicked: kaboom"}}
	for i, w := range want {
		if res[i].IsError != w.isErr || !strings.Contains(resultText(res[i]), w.text) {
			t.Errorf("call %d: %+v, want %+v", i+1, res[i], w)
		}
	}
	if len(s.Messages) != 3 {
		t.Errorf("bad calls should not end the run: %d messages", len(s.Messages))
	}
}

func TestUsageOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	block := Tool{Name: "block", Run: func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
		cancel()
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}
	a := &Agent{Model: script(turn{usage: fantasy.Usage{InputTokens: 100, OutputTokens: 9}, calls: []fantasy.ToolCall{
		call("1", "block", `{}`), call("2", "block", `{}`),
	}}), Tools: []Tool{block}}
	s := &State{}
	var step *StepDone
	var dones int
	var runErr error
	for ev, err := range a.Run(ctx, s) {
		if err != nil {
			runErr = err
			continue
		}
		switch ev := ev.(type) {
		case StepDone:
			step = &ev
		case ToolDone:
			dones++
		}
	}
	if !errors.Is(runErr, context.Canceled) {
		t.Errorf("run error %v", runErr)
	}
	if step == nil || step.Response.Usage.OutputTokens != 9 {
		t.Fatalf("StepDone usage missing: %+v", step)
	}
	if dones != 2 || s.Usage.InputTokens != 100 || len(results(s.Messages, 1)) != 2 {
		t.Errorf("dones %d usage %+v", dones, s.Usage)
	}
}

func TestStreamError(t *testing.T) {
	boom := errors.New("boom")
	a := &Agent{Model: script(turn{text: "partial", usage: fantasy.Usage{OutputTokens: 4}, err: boom})}
	s := &State{Messages: []fantasy.Message{fantasy.User("hi")}}
	var got error
	for _, err := range a.Run(t.Context(), s) {
		got = err
	}
	if got != boom || len(s.Messages) != 1 || s.Usage.OutputTokens != 4 {
		t.Errorf("err %v messages %d usage %+v", got, len(s.Messages), s.Usage)
	}
}

func TestPolicyRunsPerCall(t *testing.T) {
	// Both policies must be inside at once to pass the barrier, so they
	// cannot run serially on the dispatcher. The second serial call's
	// policy finishes first (the first waits for it), but the tools still
	// run in call order.
	var barrier sync.WaitGroup
	barrier.Add(2)
	secondDone := make(chan struct{})
	var mu sync.Mutex
	var order []string
	rec := Tool{Name: "rec", Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
		mu.Lock()
		order = append(order, string(c.Input))
		mu.Unlock()
		return Text("ok"), nil
	}}
	a := &Agent{
		Model: script(turn{calls: []fantasy.ToolCall{call("1", "rec", `{"v":"first"}`), call("2", "rec", `{"v":"second"}`)}}),
		Tools: []Tool{rec},
		Policy: func(ctx context.Context, c fantasy.ToolCall) Decision {
			barrier.Done()
			barrier.Wait()
			if c.ID == "1" {
				<-secondDone
				return Decision{Verdict: Allow, Input: []byte(`{"v":"rewritten"}`)}
			}
			defer close(secondDone)
			return Decision{Verdict: Allow}
		},
	}
	var ranWith string
	for ev, err := range a.Run(t.Context(), &State{}) {
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := ev.(ToolDone); ok && d.Call.ID == "1" {
			ranWith = string(d.Call.Input)
		}
	}
	if fmt.Sprint(order) != `[{"v":"rewritten"} {"v":"second"}]` || ranWith != `{"v":"rewritten"}` {
		t.Errorf("order %v, ToolDone input %s", order, ranWith)
	}
}

func TestConfirmOutsideAgent(t *testing.T) {
	ctx := t.Context()
	if err := Confirm(ctx, "anything"); !errors.Is(err, ErrDenied) {
		t.Errorf("no confirmer should deny, got %v", err)
	}
	ctx = WithConfirmer(ctx, func(_ context.Context, req any) error {
		if req == "rm -rf" {
			return ErrDenied
		}
		return nil
	})
	if Confirm(ctx, "ls") != nil || !errors.Is(Confirm(ctx, "rm -rf"), ErrDenied) {
		t.Error("WithConfirmer not used")
	}

	// An agent without Confirm falls back to the caller's confirmer.
	tool := Tool{Name: "sh", Run: func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
		return Text("ran"), Confirm(ctx, "rm -rf")
	}}
	a := &Agent{Model: script(turn{calls: []fantasy.ToolCall{call("1", "sh", `{}`)}}), Tools: []Tool{tool}}
	waited := false
	for ev, err := range a.Run(ctx, &State{}) {
		if err != nil {
			t.Fatal(err)
		}
		switch ev := ev.(type) {
		case ToolWaiting:
			waited = true
		case ToolDone:
			if !errors.Is(ev.Err, ErrDenied) {
				t.Errorf("done %+v", ev)
			}
		}
	}
	if !waited {
		t.Error("no ToolWaiting event")
	}
}

func TestNilRunStaysPending(t *testing.T) {
	a := &Agent{Model: script(turn{calls: []fantasy.ToolCall{call("1", "ask_user", `{"q":"?"}`)}}), Tools: []Tool{{Name: "ask_user"}}}
	s := &State{}
	for _, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(s.Pending) != 1 || len(s.Messages) != 1 {
		t.Fatalf("pending %v", s.Pending)
	}
	// Run without resolving: the call goes back through RunTools and stays pending.
	for _, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(s.Pending) != 1 {
		t.Fatalf("pending %v", s.Pending)
	}
	if _, err := a.Step(t.Context(), s, nil); !errors.Is(err, ErrPending) {
		t.Errorf("Step with pending calls: %v", err)
	}
}

// TestBuildingBlocks drives the loop by hand, as a durable server would.
func TestBuildingBlocks(t *testing.T) {
	a := &Agent{
		Model: script(turn{text: "hi", calls: []fantasy.ToolCall{call("1", "t", `{}`), call("2", "t", `{}`)}}, turn{text: "bye"}),
		Tools: []Tool{{Name: "t", Parallel: true, Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) { return Text("r" + c.ID), nil }}},
	}
	s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
	var text strings.Builder
	yield := func(ev Event) bool {
		if d, ok := ev.(TextDelta); ok {
			text.WriteString(d.Text)
		}
		return true
	}
	for range 3 {
		rd, err := a.Step(t.Context(), s, yield)
		if err != nil {
			t.Fatal(err)
		}
		if len(s.Pending) == 0 {
			if rd.Response.Text() != "bye" {
				t.Errorf("final %q", rd.Response.Text())
			}
			break
		}
		b := runTools(t, a, s.Pending, nil)
		if len(b.Results) != 2 || b.Results[1].CallID != "2" || len(b.Pending) != 0 {
			t.Fatalf("batch %+v", b)
		}
		if err := s.Apply(b); err != nil {
			t.Fatal(err)
		}
	}
	if text.String() != "hibye" || len(s.Messages) != 4 {
		t.Errorf("text %q messages %d", text.String(), len(s.Messages))
	}
	res := results(s.Messages, 2)
	if len(res) != 2 || res[0].CallID != "1" || resultText(res[0]) != "r1" || resultText(res[1]) != "r2" {
		t.Errorf("results %+v", res)
	}
}

func FuzzCallIDs(f *testing.F) {
	f.Add("a", "a", "", "a_1", "call_1")
	f.Add("", "call_1", "call_1_1", "", "x")
	f.Fuzz(func(t *testing.T, h, a, b, c, d string) {
		history := []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: h})}}}
		var ids callIDs
		seen := map[string]bool{h: true}
		for i, id := range []string{a, b, c, d} {
			got := ids.assign(history, id)
			if got == "" || seen[got] {
				t.Fatalf("id %d: %q not unique", i, got)
			}
			seen[got] = true
		}
	})
}

func TestNewToolSchema(t *testing.T) {
	type in struct {
		Path  string `json:"path" description:"file to read"`
		Limit int    `json:"limit,omitzero"`
	}
	tool := NewTool("read", "read a file", func(context.Context, in) (string, error) { return "", nil })
	want := `{"type":"object","properties":{"path":{"type":"string","description":"file to read"},"limit":{"type":"integer"}},"required":["path"],"additionalProperties":false}`
	if string(tool.Schema) != want {
		t.Fatalf("schema:\n got %s\nwant %s", tool.Schema, want)
	}
}

func TestVerdictString(t *testing.T) {
	for v, want := range map[Verdict]string{Deny: "deny", Allow: "allow", Defer: "defer", 9: "Verdict(9)"} {
		if got := v.String(); got != want {
			t.Errorf("%d: %q, want %q", uint8(v), got, want)
		}
	}
}
