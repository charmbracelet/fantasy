package chatcompletions

import (
	"testing"
)

// TestDecodeRequestRejectsAmbiguousPassthrough: a raw value the request
// keeps, whose object repeats a member name at any depth, is refused naming
// the member that holds it. The encoder cannot write it back, and readers
// of it would disagree about which value the name refers to.
func TestDecodeRequestRejectsAmbiguousPassthrough(t *testing.T) {
	base := `{"model":"m","messages":[{"role":"user","content":"hi"}]`
	for _, tc := range []struct{ body, param string }{
		// An unknown top-level member.
		{base + `,"x":{"a":1,"a":2}}`, "x"},
		{base + `,"x":[{"a":1,"a":2}]}`, "x"},
		// An unknown outer member of a function tool, kept in ToolSpec.Extra.
		{base + `,"tools":[{"type":"function","function":{"name":"f"},"x":{"a":1,"a":2}}]}`, "x"},
		// A function tool's parameters schema.
		{base + `,"tools":[{"type":"function","function":{"name":"f","parameters":{"a":1,"a":2}}}]`, "tools[0].function.parameters"},
		// A structured output schema.
		{base + `,"response_format":{"type":"json_schema","json_schema":{"name":"s","schema":{"a":1,"a":2}}}}`, "response_format.json_schema.schema"},
		// A tool_choice kept because Request.Tools is empty.
		{base + `,"tool_choice":{"type":"function","function":{"name":"a","name":"b"}}}`, "tool_choice"},
		// Members kept whole: an unmodelled response_format, and an unknown
		// reasoning_effort that is not even a string.
		{base + `,"response_format":{"type":"text","x":1,"x":2}`, "response_format"},
		{base + `,"reasoning_effort":{"x":1,"x":2}}`, "reasoning_effort"},
		// A tools list with a foreign tool, and the same list with mixed
		// strict declarations.
		{base + `,"tools":[{"type":"web_search","x":1},{"type":"function","function":{"name":"a","name":"b"}}]}`, "tools"},
		{base + `,"tools":[{"type":"function","function":{"name":"a","strict":true,"x":1,"x":2}},{"type":"function","function":{"name":"b","strict":false}}]}`, "tools"},
	} {
		checkInvalidRequest(t, tc.body, tc.param)
	}
	// The same shapes without a repeated name pass through, or are modeled.
	for _, tail := range []string{
		`,"x":{"a":1,"b":2}`,
		`,"tools":[{"type":"function","function":{"name":"f"},"x":{"a":1,"b":2}}]`,
		`,"tools":[{"type":"function","function":{"name":"f"},"parameters":{"a":1,"b":2}}]`,
		`,"response_format":{"type":"json_schema","json_schema":{"name":"s","schema":{"a":1,"b":2}}}`,
		`,"tools":[{"type":"web_search","x":1},{"type":"function","function":{"name":"a"}}]`,
		`,"response_format":{"type":"text","x":1,"y":2}`,
		`,"tool_choice":{"type":"function","function":{"name":"a"}}`,
	} {
		if _, err := DecodeRequest([]byte(base + tail + `}`)); err != nil {
			t.Errorf("%s: rejected: %v", tail, err)
		}
	}
}
