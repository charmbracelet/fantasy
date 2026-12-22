package agent

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// TestPolicyZeroDecisionDenies: Decision is fail-closed. A zero Decision
// and an unknown Verdict both deny tool execution instead of allowing it.
func TestPolicyZeroDecisionDenies(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    Decision
		text string // expected substring in the denial result
	}{
		{"zero decision", Decision{}, ErrDenied.Error()},
		{"unknown verdict", Decision{Verdict: Verdict(200), Reason: "future verdict"}, "future verdict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := false
			a := &Agent{
				Tools: []Tool{{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) {
					ran = true
					return Text("ran"), nil
				}}},
				Policy: func(context.Context, fantasy.ToolCall) Decision { return tc.d },
			}
			var done ToolDone
			b := a.RunTools(t.Context(), []fantasy.ToolCall{call("1", "t", `{}`)}, func(ev Event) bool {
				if d, ok := ev.(ToolDone); ok {
					done = d
				}
				return true
			})
			if ran {
				t.Fatal("tool ran despite denied decision")
			}
			if len(b.Results) != 1 || !b.Results[0].IsError || !errors.Is(done.Err, ErrDenied) {
				t.Fatalf("results %+v done %+v", b.Results, done)
			}
			if !strings.Contains(resultText(b.Results[0]), tc.text) {
				t.Fatalf("result text %q does not contain %q", resultText(b.Results[0]), tc.text)
			}
		})
	}
}

// TestStateForkAtStepDone: copying State at StepDone produces independent
// forks. Appending, resolving calls and recording call rewrites in one
// fork must not corrupt the other or the original.
func TestStateForkAtStepDone(t *testing.T) {
	t.Run("append", func(t *testing.T) {
		m := script(turn{text: "one"}, turn{text: "orig"}, turn{text: "fork"})
		a := &Agent{Model: m}
		// Extra capacity is what a State edited between steps may have;
		// both forks must not share a writable backing array.
		s := &State{Messages: make([]fantasy.Message, 0, 8)}
		var fork State
		saw := false
		for ev, err := range a.Run(t.Context(), s) {
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := ev.(StepDone); ok {
				fork = *s
				saw = true
			}
		}
		if !saw {
			t.Fatal("no StepDone seen")
		}
		if _, err := runAll(t, a, t.Context(), s); err != nil {
			t.Fatal(err)
		}
		if _, err := runAll(t, a, t.Context(), &fork); err != nil {
			t.Fatal(err)
		}
		if len(s.Messages) != 2 || s.Messages[1].Text() != "orig" {
			t.Fatalf("original history corrupted by fork: %+v", s.Messages)
		}
		if len(fork.Messages) != 2 || fork.Messages[1].Text() != "fork" {
			t.Fatalf("fork history: %+v", fork.Messages)
		}
	})

	t.Run("resolve", func(t *testing.T) {
		calls := []fantasy.ToolCall{
			call("1", "one", `{"v":1}`),
			call("2", "two", `{"v":2}`),
			call("3", "ask", `{"v":3}`),
		}
		a := &Agent{
			Model: script(turn{calls: calls}),
			Tools: []Tool{
				{Name: "one", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("one"), nil }},
				{Name: "two", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("two"), nil }},
				{Name: "ask"},
			},
			Policy: func(_ context.Context, c fantasy.ToolCall) Decision {
				if c.ID == "3" {
					return Decision{Verdict: Defer}
				}
				return Decision{Verdict: Allow}
			},
		}
		s := &State{Messages: make([]fantasy.Message, 1, 8)}
		s.Messages[0] = fantasy.User("go")
		var fork State
		saw := false
		for ev, err := range a.Run(t.Context(), s) {
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := ev.(StepDone); ok {
				fork = *s
				saw = true
			}
		}
		if !saw || len(s.Pending) != 1 || s.Pending[0].ID != "3" || len(s.Resolved) != 2 {
			t.Fatalf("precondition: saw=%v pending=%v resolved=%v", saw, s.Pending, s.Resolved)
		}

		if err := s.Resolve("3", Text("original"), nil); err != nil {
			t.Fatal(err)
		}
		if _, leaked := fork.Resolved["3"]; leaked {
			t.Fatal("writing the original's Resolved mutated the fork's map")
		}
		if len(s.Messages) != 3 {
			t.Fatalf("original messages %d, want tool message", len(s.Messages))
		}
		res := results(s.Messages, 2)
		if len(res) != 3 || res[2].CallID != "3" || resultText(res[2]) != "original" {
			t.Fatalf("original results %+v", res)
		}

		if err := fork.Resolve("3", Text("forked"), nil); err != nil {
			t.Fatal(err)
		}
		if len(s.Messages) != 3 {
			t.Fatalf("fork resolve changed original message count to %d", len(s.Messages))
		}
		if got := resultText(results(s.Messages, 2)[2]); got != "original" {
			t.Fatalf("fork resolve overwrote original tool result: %q", got)
		}
		if got := resultText(results(fork.Messages, 2)[2]); got != "forked" {
			t.Fatalf("fork result %q", got)
		}
	})

	t.Run("recordCalls", func(t *testing.T) {
		s := &State{
			Messages: make([]fantasy.Message, 1, 4),
			Pending:  []fantasy.ToolCall{call("1", "ask", `{"v":"orig"}`)},
		}
		s.Messages[0] = fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			fantasy.ToolCallPart(call("1", "ask", `{"v":"orig"}`)),
			fantasy.ToolCallPart(call("2", "ask", `{"v":"keep"}`)),
		}}
		fork := *s
		if err := fork.recordCalls([]fantasy.ToolCall{call("1", "ask", `{"v":"fork"}`)}, "rewritten"); err != nil {
			t.Fatal(err)
		}
		if got := string(s.Messages[0].ToolCalls()[0].Input); got != `{"v":"orig"}` {
			t.Fatalf("original history mutated by fork: %s", got)
		}
		if got := string(s.Messages[0].ToolCalls()[1].Input); got != `{"v":"keep"}` {
			t.Fatalf("original second call mutated by fork: %s", got)
		}
		if got := string(fork.Messages[0].ToolCalls()[0].Input); got != `{"v":"fork"}` {
			t.Fatalf("fork history: %s", got)
		}
	})
}

// TestStateFlushSkipsNilToolCall: a tool_call part loaded from JSON
// without a tool_call value does not panic while State writes the tool
// message for the real calls.
func TestStateFlushSkipsNilToolCall(t *testing.T) {
	s := &State{
		Messages: []fantasy.Message{
			fantasy.User("go"),
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
				{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "1", Name: "ask", Input: []byte(`{}`)}},
				{Kind: fantasy.PartToolCall}, // nil ToolCall
				{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "2", Name: "ask", Input: []byte(`{}`)}},
			}},
		},
		Pending: []fantasy.ToolCall{call("1", "ask", `{}`), call("2", "ask", `{}`)},
	}
	if err := s.Resolve("1", Text("one"), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve("2", Text("two"), nil); err != nil {
		t.Fatal(err)
	}
	if len(s.Messages) != 3 {
		t.Fatalf("messages %d", len(s.Messages))
	}
	res := results(s.Messages, 2)
	if len(res) != 2 || res[0].CallID != "1" || resultText(res[0]) != "one" || res[1].CallID != "2" || resultText(res[1]) != "two" {
		t.Fatalf("results %+v", res)
	}
}

// TestConcurrentFirstRunBusy: two concurrent first Runs on a fresh State
// must not both allocate a separate busy guard and both succeed.
func TestConcurrentFirstRunBusy(t *testing.T) {
	const n = 8
	release := make(chan struct{})
	model := fantasy.ModelFunc(func(ctx context.Context, _ *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		return func(yield func(fantasy.Event, error) bool) {
			select {
			case <-release:
			case <-ctx.Done():
				yield(fantasy.Event{}, ctx.Err())
				return
			}
			yield(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}}, nil)
			yield(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}, nil)
		}
	})
	a := &Agent{Model: model}
	s := &State{}
	var success, busy atomic.Int32
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for range n {
		wg.Go(func() {
			<-gate
			for _, err := range a.Run(context.Background(), s) {
				if errors.Is(err, ErrBusy) {
					busy.Add(1)
					return
				}
				if err != nil {
					t.Errorf("unexpected error: %v", err)
					return
				}
			}
			success.Add(1)
		})
	}
	close(gate)
	deadline := time.After(2 * time.Second)
	for busy.Load() < n-1 {
		select {
		case <-time.After(time.Millisecond):
		case <-deadline:
			close(release)
			wg.Wait()
			t.Fatalf("only %d of %d concurrent first Runs got ErrBusy; %d succeeded", busy.Load(), n, success.Load())
		}
	}
	close(release)
	wg.Wait()
	if success.Load() != 1 || busy.Load() != n-1 {
		t.Fatalf("%d succeeded, %d busy, want 1 and %d", success.Load(), busy.Load(), n-1)
	}
}

// TestPanickingYieldUnblocksWorkers: if yield panics while tool workers
// are blocked sending events, the batch closes quit so the workers exit
// instead of leaking forever.
func TestPanickingYieldUnblocksWorkers(t *testing.T) {
	runtime.GC()
	before := runtime.NumGoroutine()
	const n = 64
	var ran atomic.Int32
	a := &Agent{Tools: []Tool{{
		Name: "t", Parallel: true,
		Run: func(context.Context, fantasy.ToolCall) (Result, error) {
			ran.Add(1)
			return Text("ok"), nil
		},
	}}}
	calls := make([]fantasy.ToolCall, n)
	for i := range calls {
		calls[i] = call(fmt.Sprintf("%d", i), "t", `{}`)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("yield panic was swallowed")
			}
		}()
		a.RunTools(t.Context(), calls, func(ev Event) bool {
			if _, ok := ev.(ToolStart); ok {
				return true
			}
			panic("consumer panic")
		})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		runtime.Gosched()
		time.Sleep(5 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before+2 {
		t.Fatalf("%d goroutines after yield panic, before %d (tools ran %d): workers leaked", got, before, ran.Load())
	}
}

// TestNegativeMaxParallel: a negative MaxParallel uses the default instead
// of panicking in make(chan).
func TestNegativeMaxParallel(t *testing.T) {
	for _, maxParallel := range []int{-1, -100} {
		var ran atomic.Int32
		a := &Agent{
			MaxParallel: maxParallel,
			Tools: []Tool{{Name: "t", Parallel: true, Run: func(context.Context, fantasy.ToolCall) (Result, error) {
				ran.Add(1)
				return Text("ok"), nil
			}}},
		}
		b := a.RunTools(t.Context(), []fantasy.ToolCall{call("1", "t", `{}`), call("2", "t", `{}`)}, nil)
		if ran.Load() != 2 || len(b.Results) != 2 || b.Results[0].IsError || b.Results[1].IsError {
			t.Fatalf("MaxParallel %d: ran %d batch %+v", maxParallel, ran.Load(), b)
		}
	}
}

// TestDuplicateCallIDsLinear: thousands of duplicate tool-call IDs are
// assigned unique suffixes in linear rather than quadratic time.
func TestDuplicateCallIDsLinear(t *testing.T) {
	const n = 8000
	var ids callIDs
	seen := make(map[string]struct{}, n)
	start := time.Now()
	for range n {
		got := ids.assign(nil, "dup")
		if got == "" {
			t.Fatal("empty ID")
		}
		if _, dup := seen[got]; dup {
			t.Fatalf("duplicate assigned ID %q", got)
		}
		seen[got] = struct{}{}
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("assigning %d duplicate IDs took %v, want linear time", n, d)
	}
	for _, want := range []string{"dup", "dup_1", fmt.Sprintf("dup_%d", n-1)} {
		if _, ok := seen[want]; !ok {
			t.Errorf("missing assigned ID %q", want)
		}
	}
}
