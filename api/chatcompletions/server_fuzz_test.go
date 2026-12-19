package chatcompletions

import (
	"encoding/json/jsontext"
	"testing"
)

func FuzzDecodeRequest(f *testing.F) {
	for _, seed := range []string{
		`{"model":"m","messages":[{"role":"user","content":"hello"}]}`,
		`{"model":"m","messages":[{"role":"assistant","reasoning_content":"r","tool_calls":[{"id":"x","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]},{"role":"tool","tool_call_id":"x","content":"ok"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"},"strict":false}}],"tool_choice":"auto","temperature":0.5,"top_p":1,"max_tokens":20,"stop":["x"],"response_format":{"type":"json_schema","json_schema":{"name":"o","schema":{}}},"parallel_tool_calls":true,"x":[1,2]}`,
		`{"messages":[{"role":"developer","content":[{"type":"text","text":"d"}]}],"model":"m","stream":true,"stream_options":{"include_usage":true}}`,
		`{"model":"m","messages":[],"tools":[{"type":"web_search","web_search":{"x":1}}],"tool_choice":{"type":"web_search","web_search":{}}}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ=="}}]}]}`,
		`{`, `null`, `[]`, `{"model":"","messages":[]}`, `{"model":"m","messages":[{"role":"tool","content":"orphan"}]}`,
		// Found by fuzzing: duplicate member names pass through Extra, and
		// unknown user content parts must re-encode.
		`{"model":"0","0":{"":{"":"","":{}}}}`,
		`{"model":"0","messages":[{"role":"user","content":[{"type":"0"}]}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		req, err := DecodeRequest(body)
		if err != nil {
			return
		}
		wire, err := NewRequest(req, nil)
		if err != nil {
			t.Fatalf("accepted request does not re-encode: %v\ninput %q\nrequest %#v", err, body, req)
		}
		encoded, err := appendRequest(nil, wire)
		if err != nil {
			t.Fatalf("wire encoding failed: %v\ninput %q", err, body)
		}
		// The decoder's scanner accepts duplicate member names and Extra
		// passes them through verbatim, so validity is checked under the
		// same rules.
		if !jsontext.Value(encoded).IsValid(jsontext.AllowDuplicateNames(true)) {
			t.Fatalf("invalid JSON %q from %q", encoded, body)
		}
	})
}
