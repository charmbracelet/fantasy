package agent

import (
	"encoding/json/jsontext"
	"reflect"
	"testing"

	"charm.land/fantasy/v2"
)

// TestApplyRefusesInconsistentBatch: every pending call must be in the
// batch exactly once, and a refused batch leaves the State as it was.
func TestApplyRefusesInconsistentBatch(t *testing.T) {
	a, b := call("a", "t", `{}`), call("b", "t", `{}`)
	res := func(id string) fantasy.ToolResult {
		return fantasy.ToolResult{CallID: id, Name: "t", Parts: []fantasy.Part{fantasy.TextPart("ok")}}
	}
	changed := call("a", "t", `{"x":1}`)
	for name, batch := range map[string]Batch{
		"result twice":           {Results: []fantasy.ToolResult{res("a"), res("a")}},
		"pending twice":          {Pending: []fantasy.ToolCall{a, a}},
		"result and pending":     {Results: []fantasy.ToolResult{res("a")}, Pending: []fantasy.ToolCall{a}},
		"all, and one twice":     {Results: []fantasy.ToolResult{res("a"), res("b")}, Pending: []fantasy.ToolCall{a}},
		"left out":               {Results: []fantasy.ToolResult{res("a")}},
		"not pending":            {Results: []fantasy.ToolResult{res("a"), res("c")}},
		"with a rewritten input": {Results: []fantasy.ToolResult{res("a"), res("a")}, rewritten: []fantasy.ToolCall{changed}, Repaired: []fantasy.ToolCall{changed}},
	} {
		t.Run(name, func(t *testing.T) {
			state := func() *State {
				return &State{
					Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
						fantasy.ToolCallPart(a), fantasy.ToolCallPart(b),
					}}},
					Pending: []fantasy.ToolCall{a, b},
				}
			}
			s := state()
			if err := s.Apply(batch); err == nil {
				t.Error("Apply accepted the batch")
			}
			if want := state(); !reflect.DeepEqual(s, want) {
				t.Errorf("state changed:\n got %+v\nwant %+v", s, want)
			}
		})
	}
	// The same calls, each once, are accepted.
	s := &State{
		Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(a), fantasy.ToolCallPart(b)}}},
		Pending:  []fantasy.ToolCall{a, {ID: "b", Name: "t", Input: jsontext.Value(`{}`)}},
	}
	if err := s.Apply(Batch{Results: []fantasy.ToolResult{res("a")}, Pending: []fantasy.ToolCall{b}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(Batch{Results: []fantasy.ToolResult{res("b")}}); err != nil || len(s.Pending) != 0 || len(s.Messages) != 2 {
		t.Fatalf("err %v, state %+v", err, s)
	}
}
