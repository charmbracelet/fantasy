package chatcompletions

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"charm.land/fantasy/v2"
)

// FuzzRequestReencode checks the gateway fixed point: whatever DecodeRequest
// accepts re-encodes to valid JSON, and a second decode/encode of that output
// is byte-identical.
func FuzzRequestReencode(f *testing.F) {
	for _, seed := range []string{
		`{"model":"m","messages":[{"role":"assistant","reasoning_content":"r","tool_calls":[{"id":"x","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]},{"role":"tool","tool_call_id":"x","content":"ok"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"},"strict":false}}],"tool_choice":"auto","temperature":0.5,"top_p":1,"max_tokens":20,"stop":["x"],"response_format":{"type":"json_schema","json_schema":{"name":"o","schema":{}}},"parallel_tool_calls":true,"x":[1,2]}`,
		`{"model":"m","messages":[{"role":"system","content":[{"type":"text","text":"s"}]},{"role":"developer","content":"d"},{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ==","detail":"high"}},{"type":"input_audio","input_audio":{"data":"YQ==","format":"wav"}},{"type":"file","file":{"file_data":"data:application/pdf;base64,YQ==","filename":"a.pdf"}}]}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"a":{"type":"string"}},"required":[]},"strict":true},"description":"D"}],"tool_choice":{"type":"function","function":{"name":"f"}},"reasoning_effort":"low","n":null,"stream_options":{"include_usage":true}}`,
		`{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"c","type":"custom","custom":{"x":1},"function":{"name":"n","arguments":"{}"}}]}],"tools":[{"type":"web_search","web_search":{}}],"tool_choice":"required"}`,
		`{"model":"m","messages":[{"role":"tool","tool_call_id":"c","content":[{"type":"text","text":"ok"}]}],"max_completion_tokens":1000}`,
		`{"model":"m","messages":[{"role":"assistant","reasoning_details":[{"type":"reasoning.encrypted","data":"c2ln","id":"r2"},{"type":"x","text":"t"}],"content":null}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ=="}},{"type":"text","text":""}]}],"tools":[{"type":"function","function":{"name":"f","parameters":{"a":{"b":[1,{},{"x":null}]}},"strict":true,"x":1}}]}`,
		`{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f"}}]}],"tools":[{"type":"function","function":{"name":"f"}}]}`,
		`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{}},"x_outer":1}],"tool_choice":{"type":"function","function":{"name":"f"}}}`,
		`{"model":"m","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_object"},"tool_choice":null,"temperature":null,"parallel_tool_calls":null}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if !jsontext.Value(body).IsValid() {
			return // duplicate names: the input is not strict JSON
		}
		req, err := DecodeRequest(body)
		if err != nil {
			return
		}
		once := encodeRequest(t, req)
		if !jsontext.Value(once).IsValid(jsontext.AllowDuplicateNames(true)) {
			t.Fatalf("invalid JSON %q from %q", once, body)
		}
		again, err := DecodeRequest(once)
		if err != nil {
			t.Fatalf("gateway cannot re-decode its own output: %v\ninput %q\noutput %q", err, body, once)
		}
		twice := encodeRequest(t, again)
		if string(once) != string(twice) {
			t.Fatalf("not a fixed point\ninput %q\nonce  %q\ntwice %q", body, once, twice)
		}
	})
}

func encodeRequest(t *testing.T, req *fantasy.Request) []byte {
	t.Helper()
	wire, err := NewRequest(req, nil)
	if err != nil {
		t.Fatalf("accepted request does not re-encode: %v\nrequest %+v", err, req)
	}
	b, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("wire encoding failed: %v", err)
	}
	return b
}
