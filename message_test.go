package fantasy

import (
	"encoding/json/v2"
	"testing"
)

// TestMessageToolCallsSkipsNil: a tool_call part without a tool_call value
// (loaded from JSON, as a newer version's history or corrupted data may
// contain) is skipped rather than dereferenced.
func TestMessageToolCallsSkipsNil(t *testing.T) {
	var m Message
	if err := json.Unmarshal([]byte(`{"role":"assistant","parts":[{"kind":"tool_call"},{"kind":"tool_call","tool_call":{"id":"1","name":"t","input":{}}},{"kind":"tool_call"}]}`), &m); err != nil {
		t.Fatal(err)
	}
	calls := m.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "1" || calls[0].Name != "t" {
		t.Fatalf("ToolCalls = %+v, want only call 1", calls)
	}

	direct := Message{Parts: []Part{
		{Kind: PartToolCall},
		{Kind: PartToolCall, ToolCall: &ToolCall{ID: "2"}},
		{Kind: PartToolCall},
	}}
	calls = direct.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "2" {
		t.Fatalf("ToolCalls = %+v, want only call 2", calls)
	}
}
