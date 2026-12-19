package messages

import (
	"strings"
	"testing"
)

// TestDecodeRequestRejectsAmbiguousPassthrough: a raw value the request
// keeps, or writes back as it is, whose object repeats a member name at any
// depth, is refused naming the member that holds it. The encoder cannot
// write it back, and readers of it would disagree about which value the
// name refers to.
func TestDecodeRequestRejectsAmbiguousPassthrough(t *testing.T) {
	base := `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]`
	for _, tc := range []struct{ body, param string }{
		// An unknown top-level member.
		{base + `,"x":{"a":1,"a":2}}`, "x"},
		// An unknown member of a client tool, kept in ToolSpec.Extra.
		{base + `,"tools":[{"type":"custom","name":"f","input_schema":{},"x":{"a":1,"a":2}}]`, "tools[0].x"},
		// A client tool's input_schema, written back as it is.
		{base + `,"tools":[{"name":"f","input_schema":{"a":1,"a":2}}]`, "tools[0].input_schema"},
		// Members kept whole: a tools list with a server tool, a metadata
		// with a member other than user_id, an output_config this package
		// cannot model, and a JSON schema output format.
		{base + `,"tools":[{"type":"web_search_20250305","name":"w","x":{"a":1,"a":2}}]`, "tools"},
		{base + `,"metadata":{"user_id":"u","x":{"a":1,"a":2}}`, "metadata"},
		{base + `,"output_config":{"effort":"high","x":{"a":1,"a":2}}}`, "output_config"},
		{base + `,"output_config":{"format":{"type":"json_schema","schema":{"a":1,"a":2}}}}`, "output_config"},
	} {
		fe := checkInvalid(t, tc.body, tc.param)
		if !strings.Contains(fe.Message, "repeats an object member name") {
			t.Errorf("%s: message %q does not name the repeated member name", tc.body, fe.Message)
		}
	}
	// The same shapes without a repeated name pass through, or are modeled.
	for _, tail := range []string{
		`,"x":{"a":1,"b":2}`,
		`,"tools":[{"type":"custom","name":"f","input_schema":{},"x":{"a":1,"b":2}}]`,
		`,"tools":[{"name":"f","input_schema":{"a":1,"b":2}}]`,
		`,"tools":[{"type":"web_search_20250305","name":"w","x":1}]`,
		`,"metadata":{"user_id":"u","x":1}`,
		`,"output_config":{"effort":"high","x":1}`,
		`,"output_config":{"format":{"type":"json_schema","schema":{"a":1,"b":2}}}`,
	} {
		req, err := DecodeRequest([]byte(base + tail + `}`))
		if err != nil {
			t.Errorf("%s: rejected: %v", tail, err)
			continue
		}
		encodeRequest(t, req)
	}
}
