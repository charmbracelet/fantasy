package agent

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"charm.land/fantasy/v2"
)

// fixJSON closes a truncated object; a stand-in for a real repairer.
func fixJSON(_ context.Context, c fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
	if !c.Invalid {
		return c, false
	}
	raw, err := jsontext.AppendUnquote(nil, c.Input)
	if err != nil {
		return c, false
	}
	c.Input, c.Invalid = jsontext.Value(string(raw)+`"x"}`), false
	return c, true
}

func echoTool(name string, ran *counter) Tool {
	return Tool{Name: name, Run: func(_ context.Context, c fantasy.ToolCall) (Result, error) {
		ran.add(c.ID)
		return Text(name + " " + string(c.Input)), nil
	}}
}

func TestRepair(t *testing.T) {
	cases := []struct {
		name    string
		call    fantasy.ToolCall
		repair  func(context.Context, fantasy.ToolCall, error) (fantasy.ToolCall, bool)
		ran     bool
		result  string // substring of the tool result text
		history string // input recorded in the assistant message
	}{
		{"malformed JSON repaired", call("1", "view", `{"path":`), fixJSON, true, `view {"path":"x"}`, `{"path":"x"}`},
		{"declined", call("1", "view", `{"path":`), func(_ context.Context, c fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
			return c, false
		}, false, "not valid JSON", `"{\"path\":"`},
		{"still invalid JSON", call("1", "view", `{"path":`), func(_ context.Context, c fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
			c.Input = jsontext.Value(`{"path":`)
			return c, true
		}, false, "not valid JSON", `"{\"path\":"`},
		{"not an object", call("1", "view", `{"path":`), func(_ context.Context, c fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
			c.Input, c.Invalid = jsontext.Value(`["x"]`), false
			return c, true
		}, false, "not valid JSON", `"{\"path\":"`},
		{"still marked invalid", call("1", "view", `{"path":`), func(_ context.Context, c fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
			c.Input = jsontext.Value(`{}`)
			return c, true
		}, false, "not valid JSON", `"{\"path\":"`},
		{"unknown tool renamed", call("1", "read_file", `{"path":"a"}`), func(_ context.Context, c fantasy.ToolCall, err error) (fantasy.ToolCall, bool) {
			if !strings.Contains(err.Error(), "unknown tool") {
				return c, false
			}
			c.Name = "view"
			return c, true
		}, true, `view {"path":"a"}`, `{"path":"a"}`},
		{"renamed to another unknown tool", call("1", "read_file", `{}`), func(_ context.Context, c fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
			c.Name = "cat"
			return c, true
		}, false, `unknown tool "read_file"`, `{}`},
		{"ID change ignored", call("1", "view", `{"path":`), func(ctx context.Context, c fantasy.ToolCall, err error) (fantasy.ToolCall, bool) {
			c, ok := fixJSON(ctx, c, err)
			c.ID = "other"
			return c, ok
		}, true, `view {"path":"x"}`, `{"path":"x"}`},
		{"panic", call("1", "view", `{"path":`), func(context.Context, fantasy.ToolCall, error) (fantasy.ToolCall, bool) {
			panic("repairer bug")
		}, false, "repair of view panicked: repairer bug", `"{\"path\":"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ran counter
			a := &Agent{Model: script(turn{calls: []fantasy.ToolCall{tc.call}}), Tools: []Tool{echoTool("view", &ran)}, Repair: tc.repair}
			s := &State{}
			evs, err := runAll(t, a, t.Context(), s)
			if err != nil {
				t.Fatal(err)
			}
			if (ran.get("1") == 1) != tc.ran {
				t.Fatalf("ran %v, want %v", ran.n, tc.ran)
			}
			res := results(s.Messages, 1)
			if len(res) != 1 || res[0].CallID != "1" || res[0].IsError == tc.ran || !strings.Contains(resultText(res[0]), tc.result) {
				t.Errorf("result %+v, want %q", res, tc.result)
			}
			got := s.Messages[0].ToolCalls()[0]
			if string(got.Input) != tc.history || got.ID != "1" || tc.ran && got.Invalid {
				t.Errorf("history %+v, want input %s", got, tc.history)
			}
			repaired := 0
			for _, ev := range evs {
				if r, ok := ev.(ToolRepaired); ok {
					repaired++
					if r.Original.ID != "1" || r.Repaired.ID != "1" || string(r.Repaired.Input) != tc.history {
						t.Errorf("event %+v", r)
					}
				}
			}
			if (repaired == 1) != tc.ran || repaired > 1 {
				t.Errorf("%d ToolRepaired events", repaired)
			}
			mustJSON(t, s)
		})
	}
}

func TestRepairEventOrderAndPolicy(t *testing.T) {
	var ran counter
	var policySaw atomic.Value
	a := &Agent{
		Model: script(turn{calls: []fantasy.ToolCall{call("1", "view", `{"path":`), call("2", "view", `{"path":"ok"}`)}}),
		Tools: []Tool{echoTool("view", &ran)},
		Repair: func(ctx context.Context, c fantasy.ToolCall, err error) (fantasy.ToolCall, bool) {
			if c.ID != "1" {
				t.Errorf("Repair called for valid call %s", c.ID)
			}
			return fixJSON(ctx, c, err)
		},
		Policy: func(_ context.Context, c fantasy.ToolCall) Decision {
			if c.ID == "1" {
				policySaw.Store(string(c.Input))
			}
			return Decision{Verdict: Allow}
		},
	}
	evs, err := runAll(t, a, t.Context(), &State{})
	if err != nil {
		t.Fatal(err)
	}
	var seq []string
	for _, ev := range evs {
		switch ev := ev.(type) {
		case ToolStart:
			seq = append(seq, "call"+ev.Call.ID)
		case ToolRepaired:
			seq = append(seq, "repaired"+ev.Original.ID)
		case ToolRunning:
			seq = append(seq, "running"+ev.CallID)
		case ToolDone:
			seq = append(seq, "done"+ev.Call.ID)
			if ev.Call.ID == "1" && string(ev.Call.Input) != `{"path":"x"}` {
				t.Errorf("ToolDone input %s", ev.Call.Input)
			}
		}
	}
	if got := fmt.Sprint(seq); got != "[call1 call2 repaired1 running1 done1 running2 done2]" {
		t.Errorf("order %s", got)
	}
	if policySaw.Load() != `{"path":"x"}` {
		t.Errorf("policy saw %v", policySaw.Load())
	}
}

func TestRepairNeverForTruncated(t *testing.T) {
	for _, tr := range []turn{
		{finish: fantasy.FinishLength, calls: []fantasy.ToolCall{call("1", "view", `{"path":`)}},
		{finish: fantasy.FinishContentFilter, calls: []fantasy.ToolCall{call("1", "nope", `{}`)}},
		{finish: fantasy.FinishStop, calls: []fantasy.ToolCall{call("1", "view", `{"path":`)}},
		{openLast: true, calls: []fantasy.ToolCall{call("1", "view", `{}`), call("2", "view", `{"pa`)}},
	} {
		var repairs atomic.Int32
		var ran counter
		a := &Agent{Model: script(tr), Tools: []Tool{echoTool("view", &ran)},
			Repair: func(_ context.Context, c fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
				repairs.Add(1)
				return c, false
			}}
		s := &State{}
		evs, err := runAll(t, a, t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		if repairs.Load() != 0 || ran.total() != 0 {
			t.Errorf("finish %s: repairs %d runs %v", tr.finish, repairs.Load(), ran.n)
		}
		for _, ev := range evs {
			if d, ok := ev.(ToolDone); ok && !errors.Is(d.Err, ErrTruncated) {
				t.Errorf("finish %s: %v", tr.finish, d.Err)
			}
		}
	}
}

func TestRepairedDeferredCallPersists(t *testing.T) {
	var ran counter
	approved := atomic.Bool{}
	a := &Agent{
		Model:  script(turn{calls: []fantasy.ToolCall{call("1", "view", `{"path":`)}}),
		Tools:  []Tool{echoTool("view", &ran)},
		Repair: fixJSON,
		Policy: func(context.Context, fantasy.ToolCall) Decision {
			if approved.Load() {
				return Decision{Verdict: Allow}
			}
			return Decision{Verdict: Defer}
		},
	}
	s := &State{}
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	s = reload(t, s)
	if c := s.Messages[0].ToolCalls()[0]; string(c.Input) != `{"path":"x"}` || c.Invalid || string(s.Pending[0].Input) != `{"path":"x"}` {
		t.Fatalf("history %+v pending %+v", c, s.Pending)
	}
	approved.Store(true)
	if _, err := runAll(t, a, t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if ran.get("1") != 1 || resultText(results(s.Messages, 1)[0]) != `view {"path":"x"}` {
		t.Errorf("runs %v results %+v", ran.n, results(s.Messages, 1))
	}
}
