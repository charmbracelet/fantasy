package messages

import (
	"testing"
)

// TestDecodeRequestRejectsTopLevelDuplicates: a repeated top-level member
// name is rejected, not merged: two messages arrays must not become one turn
// twice, two system prompts must not be joined, and a second tool_choice
// (null included, which used to mean "absent after an earlier value") is
// refused as well.
func TestDecodeRequestRejectsTopLevelDuplicates(t *testing.T) {
	base := `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"hi"}]`
	for _, tc := range []struct{ body, param string }{
		{`{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"a"}],"messages":[{"role":"user","content":"b"}]}`, "messages"},
		{`{"model":"m","max_tokens":16,"system":"x","system":"y","messages":[{"role":"user","content":"hi"}]}`, "system"},
		{`{"model":"m","max_tokens":16,"tools":[{"name":"f","input_schema":{"type":"object"}}],"tools":[{"name":"g","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"hi"}]}`, "tools"},
		{base + `,"temperature":0.5,"temperature":1}`, "temperature"},
		{base + `,"tools":[{"name":"f","input_schema":{}}],"tool_choice":{"type":"auto"},"tool_choice":null}`, "tool_choice"},
		{base + `,"tool_choice":null,"tool_choice":{"type":"auto"}}`, "tool_choice"},
		{base + `,"stop_sequences":["a"],"stop_sequences":null}`, "stop_sequences"},
		{base + `,"thinking":{"type":"enabled","budget_tokens":1000},"thinking":null}`, "thinking"},
		{base + `,"metadata":{"user_id":"u"},"metadata":null}`, "metadata"},
		{base + `,"x":1,"x":2}`, "x"},
		{`{"model":"a","model":"b","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, "model"},
	} {
		checkInvalid(t, tc.body, tc.param)
	}
	// One occurrence of an escaped name is not a duplicate.
	if _, err := DecodeRequest([]byte(base + `,"x":"\u0078"}`)); err != nil {
		t.Errorf("single escaped name rejected: %v", err)
	}
}
