package agent

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"charm.land/fantasy/v2"
)

// counter counts calls by ID.
type counter struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *counter) add(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == nil {
		c.n = map[string]int{}
	}
	c.n[id]++
}

func (c *counter) get(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[id]
}

func (c *counter) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.n {
		n += v
	}
	return n
}

func runAll(t *testing.T, a *Agent, ctx context.Context, s *State) ([]Event, error) {
	t.Helper()
	var evs []Event
	var last error
	for ev, err := range a.Run(ctx, s) {
		if err != nil {
			last = err
			continue
		}
		evs = append(evs, ev)
	}
	return evs, last
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func reload(t *testing.T, s *State) *State {
	t.Helper()
	out := &State{}
	if err := json.Unmarshal(mustJSON(t, s), out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMalformedInputIsPersistedValidAndNeverRun(t *testing.T) {
	var ran counter
	rec := Tool{Name: "t", Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
		ran.add(c.ID)
		return Text("ran with " + string(c.Input)), nil
	}}
	m := script(turn{calls: []fantasy.ToolCall{
		call("bad", "t", `{"a":`),
		call("empty", "t", ``),
		{ID: "nil", Name: "t"},
		call("later", "ask", `{"q":1}`),
	}})
	a := &Agent{Model: m, Tools: []Tool{rec, {Name: "ask"}}}
	s := &State{}
	evs, err := runAll(t, a, t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if ran.get("bad") != 0 || ran.get("empty") != 1 || ran.get("nil") != 1 {
		t.Fatalf("runs %v", ran.n)
	}
	for _, ev := range evs {
		if d, ok := ev.(ToolDone); ok && d.Call.ID == "bad" {
			if string(d.Call.Input) != `"{\"a\":"` || !d.Call.Invalid || !errors.Is(d.Err, errInvalidInput) {
				t.Errorf("bad ToolDone %+v", d)
			}
		}
	}
	for _, c := range s.Messages[0].ToolCalls() {
		if !c.Input.IsValid() {
			t.Errorf("persisted invalid input for %s: %q", c.ID, c.Input)
		}
	}
	if len(s.Pending) != 1 || s.Pending[0].ID != "later" {
		t.Fatalf("pending %v", s.Pending)
	}
	s = reload(t, s)
	if err := s.Resolve("later", Text("answered"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	reqs := m.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests %d", len(reqs))
	}
	mustJSON(t, reqs[1].Messages)
	res := results(s.Messages, 1)
	if len(res) != 4 || res[0].CallID != "bad" || !res[0].IsError || resultText(res[3]) != "answered" {
		t.Errorf("results %+v", res)
	}
}

func TestBreakOnToolWaitingCancelsEverything(t *testing.T) {
	var ran counter
	edit := Tool{Name: "edit", Run: func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
		ran.add(c.ID)
		return Result{}, Confirm(ctx, "diff "+c.ID)
	}}
	a := &Agent{
		Model: script(turn{calls: []fantasy.ToolCall{call("1", "edit", `{}`), call("2", "edit", `{}`), call("3", "edit", `{}`)}}),
		Tools: []Tool{edit},
		Confirm: func(ctx context.Context, _ fantasy.ToolCall, _ any) error {
			<-ctx.Done() // the user never answers
			return ctx.Err()
		},
	}
	s := &State{}
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := ev.(ToolWaiting); ok {
			break
		}
	}
	if len(s.Pending) != 0 || len(s.Messages) != 2 {
		t.Fatalf("pending %v messages %d", s.Pending, len(s.Messages))
	}
	res := results(s.Messages, 1)
	for i, r := range res {
		if r.CallID != fmt.Sprint(i+1) || !r.IsError {
			t.Errorf("result %d: %+v", i, r)
		}
	}
	if len(res) != 3 || ran.get("2") != 0 || ran.get("3") != 0 {
		t.Errorf("results %d, runs %v", len(res), ran.n)
	}
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if ran.total() != 1 {
		t.Errorf("resume re-dispatched a canceled call: %v", ran.n)
	}
}

func TestParentCancelSettlesPendingCalls(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	var policies, ran counter
	canceler := Tool{Name: "cancel", Parallel: true, Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		<-entered // the blocking policy is waiting
		cancel()
		return Text("ok"), nil
	}}
	a := &Agent{
		Model: script(
			turn{calls: []fantasy.ToolCall{call("1", "slow", `{}`), call("2", "ask", `{}`), call("3", "cancel", `{}`)}},
			turn{text: "next"},
		),
		Tools: []Tool{{Name: "slow", Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
			ran.add(c.ID)
			return Text("ran"), nil
		}}, {Name: "ask"}, canceler},
		Policy: func(ctx context.Context, c fantasy.ToolCall) Decision {
			policies.add(c.ID)
			if c.ID == "1" {
				close(entered)
				<-ctx.Done()
				return Decision{Verdict: Defer}
			}
			return Decision{}
		},
	}
	s := &State{}
	evs, err := runAll(t, a, ctx, s)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	done := map[string]int{}
	for _, ev := range evs {
		if d, ok := ev.(ToolDone); ok {
			done[d.Call.ID]++
		}
	}
	if done["1"] != 1 || done["2"] != 1 || done["3"] != 1 {
		t.Errorf("ToolDone counts %v", done)
	}
	if len(s.Pending) != 0 {
		t.Fatalf("canceled batch left %v pending", s.Pending)
	}
	res := results(s.Messages, 1)
	if len(res) != 3 || res[0].CallID != "1" || !res[0].IsError || !res[1].IsError || res[2].IsError {
		t.Errorf("results %+v", res)
	}
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if ran.total() != 0 || policies.get("1") != 1 {
		t.Errorf("canceled call redispatched: runs %v policies %v", ran.n, policies.n)
	}
	if s.Messages[len(s.Messages)-1].Text() != "next" {
		t.Errorf("did not continue: %+v", s.Messages)
	}
}

func TestResponseDone(t *testing.T) {
	t.Run("break means nothing runs", func(t *testing.T) {
		var policies, ran counter
		a := &Agent{
			Model: script(turn{text: "hi", calls: []fantasy.ToolCall{call("1", "t", `{}`), call("2", "t", `{}`)}}),
			Tools: []Tool{{Name: "t", Parallel: true, Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
				ran.add(c.ID)
				return Result{}, nil
			}}},
			Policy: func(_ context.Context, c fantasy.ToolCall) Decision { policies.add(c.ID); return Decision{} },
		}
		s := &State{}
		for ev, err := range a.Run(t.Context(), s) {
			if err != nil {
				t.Fatal(err)
			}
			if rd, ok := ev.(ResponseDone); ok {
				if len(rd.Calls) != 2 || rd.Response.Text() != "hi" || len(s.Messages) != 1 || len(s.Pending) != 2 {
					t.Fatalf("ResponseDone %+v, state %+v", rd, s)
				}
				mustJSON(t, s) // the persistence point
				break
			}
		}
		if policies.total() != 0 || ran.total() != 0 {
			t.Errorf("policies %v runs %v", policies.n, ran.n)
		}
		if len(s.Pending) != 0 || len(results(s.Messages, 1)) != 2 {
			t.Errorf("calls not answered as canceled: %+v", s)
		}
	})
	t.Run("emitted before tool events, for text-only and truncated, not for resume", func(t *testing.T) {
		a := &Agent{
			Model: script(
				turn{calls: []fantasy.ToolCall{call("1", "t", `{}`), call("2", "ask", `{}`)}},
				turn{finish: fantasy.FinishLength, calls: []fantasy.ToolCall{call("3", "t", `{}`)}},
			),
			Tools: []Tool{{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil }}, {Name: "ask"}},
		}
		s := &State{}
		kinds := func(evs []Event) (out []string) {
			for _, ev := range evs {
				switch ev.(type) {
				case ResponseDone, ToolCall, ToolDone, StepDone:
					out = append(out, fmt.Sprintf("%T", ev)[len("agent."):])
				}
			}
			return out
		}
		evs, err := runAll(t, a, t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(kinds(evs)); got != "[ResponseDone ToolCall ToolCall ToolDone StepDone]" {
			t.Errorf("first run %s", got)
		}
		if err := s.Resolve("2", Text("yes"), nil); err != nil {
			t.Fatal(err)
		}
		evs, _ = runAll(t, a, t.Context(), s)
		if got := fmt.Sprint(kinds(evs)); got != "[ResponseDone ToolCall ToolDone StepDone]" {
			t.Errorf("truncated run %s", got)
		}
		// Pending-only resume: no model call, no ResponseDone.
		s.Messages = append(s.Messages, fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(call("9", "ask", `{}`))}})
		s.Pending = []fantasy.ToolCall{call("9", "ask", `{}`)}
		evs, _ = runAll(t, a, t.Context(), s)
		if got := fmt.Sprint(kinds(evs)); got != "[ToolCall StepDone]" {
			t.Errorf("resume %s", got)
		}
	})
	t.Run("text only", func(t *testing.T) {
		evs, _ := runAll(t, &Agent{Model: script(turn{text: "hello"})}, t.Context(), &State{})
		if rd, ok := evs[len(evs)-2].(ResponseDone); !ok || rd.Response.Text() != "hello" {
			t.Errorf("events %v", evs)
		}
	})
}

func TestCallIDsAcrossTranscript(t *testing.T) {
	ids := func(s *State) (out []string) {
		for _, m := range s.Messages {
			for _, c := range m.ToolCalls() {
				out = append(out, c.ID)
			}
		}
		return out
	}
	echo := Tool{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil }}
	t.Run("consecutive and resumed turns", func(t *testing.T) {
		m := script(
			turn{calls: []fantasy.ToolCall{call("", "t", `{}`)}},
			turn{calls: []fantasy.ToolCall{call("", "t", `{}`), call("call_1", "t", `{}`)}},
			turn{calls: []fantasy.ToolCall{call("", "ask", `{}`)}},
			turn{calls: []fantasy.ToolCall{call("", "t", `{}`)}},
		)
		a := &Agent{Model: m, Tools: []Tool{echo, {Name: "ask"}}}
		s := &State{}
		if _, err := runAll(t, a, t.Context(), s); err != nil {
			t.Fatal(err)
		}
		s = reload(t, s)
		if err := s.Resolve(s.Pending[0].ID, Text("x"), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := runAll(t, a, t.Context(), s); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(ids(s)); got != "[call_1 call_2 call_1_1 call_3 call_4]" {
			t.Errorf("ids %s", got)
		}
		// Every result answers a call in the assistant message before it.
		for i, m := range s.Messages {
			for _, p := range m.Parts {
				if p.ToolResult == nil || m.Role != fantasy.RoleTool {
					continue
				}
				found := false
				for _, c := range s.Messages[i-1].ToolCalls() {
					found = found || c.ID == p.ToolResult.CallID
				}
				if !found {
					t.Errorf("result %s has no call", p.ToolResult.CallID)
				}
			}
		}
	})
	t.Run("provider call and result renamed together, never run", func(t *testing.T) {
		var ran counter
		search := Tool{Name: "web_search", Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
			ran.add(c.ID)
			return Result{}, nil
		}}
		pc := fantasy.ToolCall{ID: "ws", Name: "web_search", Input: []byte(`{}`), Provider: true}
		pr := fantasy.ToolResultPart(fantasy.ToolResult{CallID: "ws", Name: "web_search", Parts: []fantasy.Part{fantasy.TextPart("hits")}})
		a := &Agent{Model: script(turn{calls: []fantasy.ToolCall{pc}, extra: []fantasy.Part{pr}, finish: fantasy.FinishStop}), Tools: []Tool{search}}
		s := &State{Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(call("ws", "t", `{}`))}}, {Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: "ws"})}}}}
		evs, err := runAll(t, a, t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		last := s.Messages[len(s.Messages)-1]
		if len(last.Parts) != 2 || last.Parts[0].ToolCall.ID != "ws_1" || last.Parts[1].ToolResult.CallID != "ws_1" {
			t.Errorf("provider pair %+v %+v", last.Parts[0].ToolCall, last.Parts[1].ToolResult)
		}
		for _, ev := range evs {
			if _, ok := ev.(ToolDone); ok {
				t.Errorf("provider call got ToolDone")
			}
		}
		if ran.total() != 0 || len(s.Pending) != 0 {
			t.Errorf("provider call ran: %v", ran.n)
		}
		b := a.RunTools(t.Context(), []fantasy.ToolCall{pc}, nil)
		if ran.total() != 0 || len(b.Results) != 0 || len(b.Pending) != 0 {
			t.Errorf("RunTools ran a provider call: %+v", b)
		}
	})
}

func TestPartsOrderedByIndex(t *testing.T) {
	var mu sync.Mutex
	var order []string
	rec := Tool{Name: "t", Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
		mu.Lock()
		order = append(order, c.ID)
		mu.Unlock()
		return Text("ok"), nil
	}}
	a0, a1 := fantasy.ToolCallPart(call("a", "t", `{}`)), fantasy.ToolCallPart(call("b", "t", `{}`))
	raw := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "a", Name: "t"}}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "b", Name: "t"}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &a1},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &a0},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	s := &State{}
	if _, err := runAll(t, &Agent{Model: script(turn{raw: raw}), Tools: []Tool{rec}}, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(order) != "[a b]" || s.Messages[0].ToolCalls()[0].ID != "a" {
		t.Errorf("order %v, message %+v", order, s.Messages[0])
	}
}

func TestResolveThenSteer(t *testing.T) {
	m := script(turn{calls: []fantasy.ToolCall{call("1", "ask", `{}`), call("2", "t", `{}`)}}, turn{text: "ok"})
	a := &Agent{Model: m, Tools: []Tool{{Name: "ask"}, {Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("r"), nil }}}}
	s := &State{}
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve("1", Text("yes"), nil); err != nil {
		t.Fatal(err)
	}
	s.Messages = append(s.Messages, fantasy.User("also do X"))
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range s.Messages {
		roles = append(roles, m.Role.String())
	}
	if fmt.Sprint(roles) != "[assistant tool user assistant]" {
		t.Errorf("roles %v", roles)
	}
	if r := results(s.Messages, 1); len(r) != 2 || r[0].CallID != "1" || r[1].CallID != "2" {
		t.Errorf("results %+v", r)
	}
}

func TestStepCommitBoundary(t *testing.T) {
	t.Run("stop on delta commits nothing", func(t *testing.T) {
		evs := turn{text: "hello"}.events()
		evs = append(evs[:1:1], append([]fantasy.Event{{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{OutputTokens: 3}}}, evs[1:]...)...)
		a := &Agent{Model: script(turn{raw: evs})}
		s := &State{Messages: []fantasy.Message{fantasy.User("hi")}}
		_, err := a.Step(t.Context(), s, func(Event) bool { return false })
		if !errors.Is(err, ErrStopped) || len(s.Messages) != 1 || s.Usage.OutputTokens != 3 {
			t.Errorf("err %v state %+v", err, s)
		}
	})
	t.Run("truncated calls are answered, not yielded", func(t *testing.T) {
		a := &Agent{Model: script(turn{finish: fantasy.FinishLength, calls: []fantasy.ToolCall{call("1", "t", `{"a`)}})}
		s := &State{}
		yields := 0
		rd, err := a.Step(t.Context(), s, func(ev Event) bool {
			if _, ok := ev.(ToolInputDelta); !ok {
				yields++
			}
			return true
		})
		if err != nil || yields != 0 || len(rd.Rejected) != 1 || len(rd.Calls) != 0 || len(s.Messages) != 2 || len(s.Pending) != 0 {
			t.Errorf("err %v yields %d rd %+v state %+v", err, yields, rd, s)
		}
	})
	t.Run("pending state is not touched", func(t *testing.T) {
		s := &State{Messages: []fantasy.Message{fantasy.User("x")}, Pending: []fantasy.ToolCall{call("1", "t", `{}`)}}
		if _, err := (&Agent{Model: script()}).Step(t.Context(), s, nil); !errors.Is(err, ErrPending) || len(s.Messages) != 1 {
			t.Errorf("err %v", err)
		}
	})
}

func TestPanicsSettleBeforeSuccessor(t *testing.T) {
	for _, where := range []string{"policy", "confirm"} {
		t.Run(where, func(t *testing.T) {
			var successor atomic.Bool
			a := &Agent{
				Model: script(turn{calls: []fantasy.ToolCall{call("1", "boom", `{}`), call("2", "next", `{}`)}}),
				Tools: []Tool{
					{Name: "boom", Run: func(ctx context.Context, _ fantasy.ToolCall) (Result, error) { return Result{}, Confirm(ctx, "x") }},
					{Name: "next", Run: func(context.Context, fantasy.ToolCall) (Result, error) { successor.Store(true); return Text("ok"), nil }},
				},
				Policy: func(_ context.Context, c fantasy.ToolCall) Decision {
					if where == "policy" && c.ID == "1" {
						panic("policy bug")
					}
					return Decision{}
				},
				Confirm: func(context.Context, fantasy.ToolCall, any) error {
					if where == "confirm" {
						panic("confirm bug")
					}
					return nil
				},
			}
			s := &State{}
			evs, err := runAll(t, a, t.Context(), s)
			if err != nil {
				t.Fatal(err)
			}
			var seq []string
			for _, ev := range evs {
				switch ev := ev.(type) {
				case ToolDone:
					seq = append(seq, "done"+ev.Call.ID)
				case ToolRunning:
					if ev.CallID == "2" {
						seq = append(seq, "running2")
					}
				}
			}
			if fmt.Sprint(seq) != "[done1 running2 done2]" {
				t.Errorf("event order %v", seq)
			}
			res := results(s.Messages, 1)
			if !successor.Load() || len(res) != 2 || !res[0].IsError || res[1].IsError {
				t.Errorf("results %+v", res)
			}
		})
	}
}

func TestBreakUnblocksManyProducers(t *testing.T) {
	var calls []fantasy.ToolCall
	for i := range 100 {
		calls = append(calls, call(fmt.Sprint(i), "chatty", `{}`))
	}
	chatty := Tool{Name: "chatty", Parallel: true, Run: func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
		for range 5 {
			if err := Confirm(ctx, "?"); err != nil {
				return Result{}, err
			}
		}
		return Text("ok"), nil
	}}
	a := &Agent{Model: script(turn{calls: calls}), Tools: []Tool{chatty}, MaxParallel: 100,
		Confirm: func(context.Context, fantasy.ToolCall, any) error { return nil }}
	s := &State{}
	n := 0
	for range a.Run(t.Context(), s) {
		if n++; n == 120 {
			break
		}
	}
	if len(s.Pending) != 0 || len(results(s.Messages, 1)) != 100 {
		t.Errorf("pending %d", len(s.Pending))
	}
}

func TestApplyKeepsPolicyRewriteOnDefer(t *testing.T) {
	var approved atomic.Bool
	var ranWith atomic.Value
	deploy := Tool{Name: "deploy", Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
		ranWith.Store(string(c.Input))
		return Text("deployed"), nil
	}}
	var seen []string
	a := &Agent{
		Model: script(turn{calls: []fantasy.ToolCall{call("1", "deploy", `{"env":"prod"}`), call("2", "noop", `{}`)}}),
		Tools: []Tool{deploy, {Name: "noop", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil }}},
		Policy: func(_ context.Context, c fantasy.ToolCall) Decision {
			if c.Name != "deploy" {
				return Decision{}
			}
			seen = append(seen, string(c.Input)) // serial per run: only one deploy call
			if !approved.Load() {
				return Decision{Verdict: Defer, Input: []byte(`{"env":"staging"}`)}
			}
			return Decision{}
		},
	}
	s := &State{}
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if len(s.Pending) != 1 || string(s.Pending[0].Input) != `{"env":"staging"}` {
		t.Fatalf("pending %+v", s.Pending)
	}
	s = reload(t, s)
	if string(s.Pending[0].Input) != `{"env":"staging"}` {
		t.Fatalf("rewrite lost in JSON: %+v", s.Pending)
	}
	approved.Store(true)
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if ranWith.Load() != `{"env":"staging"}` || fmt.Sprint(seen) != `[{"env":"prod"} {"env":"staging"}]` {
		t.Errorf("ran with %v, policy saw %v", ranWith.Load(), seen)
	}
	if res := results(s.Messages, 1); len(res) != 2 || resultText(res[0]) != "deployed" || len(s.Pending) != 0 {
		t.Errorf("results %+v pending %v", res, s.Pending)
	}
}

func TestApplyClearsProviderPending(t *testing.T) {
	pc := fantasy.ToolCall{ID: "ws", Name: "web_search", Input: []byte(`{}`), Provider: true}
	local := call("1", "t", `{}`)
	var ran counter
	a := &Agent{Tools: []Tool{
		{Name: "t", Run: func(context.Context, fantasy.ToolCall) (Result, error) { return Text("ok"), nil }},
		{Name: "web_search", Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) { ran.add(c.ID); return Result{}, nil }},
	}}
	for _, pending := range [][]fantasy.ToolCall{{pc}, {local, pc}} {
		s := &State{
			Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(local), fantasy.ToolCallPart(pc)}}},
			Pending:  pending,
		}
		if len(pending) == 1 {
			s.Resolved = map[string]fantasy.ToolResult{"1": {CallID: "1", Name: "t"}}
		}
		if err := s.Apply(a.RunTools(t.Context(), s.Pending, nil)); err != nil {
			t.Fatal(err)
		}
		if len(s.Pending) != 0 || len(s.Resolved) != 0 || len(s.Messages) != 2 {
			t.Errorf("pending %v resolved %v messages %d", s.Pending, s.Resolved, len(s.Messages))
		}
		if r := results(s.Messages, 1); len(r) != 1 || r[0].CallID != "1" {
			t.Errorf("tool message %+v", r)
		}
	}
	if ran.total() != 0 {
		t.Errorf("provider call ran")
	}
}

func TestProviderResultsPairWithDuplicateIDs(t *testing.T) {
	pc := fantasy.ToolCall{ID: "ws", Name: "web_search", Input: []byte(`{}`), Provider: true}
	result := func(text string) fantasy.Part {
		return fantasy.ToolResultPart(fantasy.ToolResult{CallID: "ws", Name: "web_search", Parts: []fantasy.Part{fantasy.TextPart(text)}})
	}
	s := &State{}
	_, err := runAll(t, &Agent{Model: script(turn{
		calls: []fantasy.ToolCall{pc, pc}, extra: []fantasy.Part{result("first"), result("second")}, finish: fantasy.FinishStop,
	})}, t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range s.Messages[0].Parts {
		switch {
		case p.ToolCall != nil:
			got = append(got, "call "+p.ToolCall.ID)
		case p.ToolResult != nil:
			got = append(got, "result "+p.ToolResult.CallID+" "+resultText(*p.ToolResult))
		}
	}
	if fmt.Sprint(got) != "[call ws call ws_1 result ws first result ws_1 second]" {
		t.Errorf("pairs %v", got)
	}
}
