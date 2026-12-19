package responses

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
)

// FuzzDecodeRequest checks that DecodeRequest never panics and that whatever
// it accepts re-encodes through the package's own NewRequest to strict JSON:
// no raw value it keeps may hold a member name the encoder refuses.
func FuzzDecodeRequest(f *testing.F) {
	for _, seed := range []string{
		`{"model":"m","input":"hi"}`,
		`{"model":"m","instructions":"be brief","input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"c1","name":"f","arguments":"{\"a\":1}"},{"type":"function_call_output","call_id":"c1","output":"ok"}],"tools":[{"type":"function","name":"f","parameters":{"type":"object"},"strict":false}],"tool_choice":"auto","temperature":0.5,"max_output_tokens":16}`,
		`{"model":"m","input":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"one"}],"encrypted_content":"ZW5j"}],"reasoning":{"effort":"high","summary":"auto"},"include":["reasoning.encrypted_content"],"store":false}`,
		`{"model":"m","input":"hi","tools":[{"type":"function","name":"f"},{"type":"web_search"}],"tool_choice":{"type":"web_search"},"text":{"format":{"type":"json_object"}},"metadata":{"k":"v"},"stream":true,"unknown":[1]}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,YQ=="},{"type":"input_file","file_data":"data:application/pdf;base64,YQ==","filename":"a.pdf"}]}]}`,
		`{`, `null`, `[]`, `{"model":"","input":[]}`, `{"model":"m","input":[{"type":"web_search_call","id":"ws_1"}]}`,
		`{"model":"m","input":"hi","temperature":null,"top_p":null,"max_output_tokens":null,"store":null,"reasoning":null,"text":null}`,
		`{"model":"0","0":{"":{"":"","":{}}}}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"x","logprobs":1}]}]}`,
		// Repeated member names, at the top level and in every raw value the
		// decoder keeps, are refused; so is a file_data without a filename.
		`{"model":"m","input":"a","input":"b"}`,
		`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":{"a":1,"a":2}}]}`,
		`{"model":"m","input":"hi","text":{"format":{"type":"json_schema","name":"o","schema":{"a":1,"a":2}}}}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_data":"data:application/pdf;base64,YQ=="}]}]}`,
		`{"model":"m","input":[{"type":"function_call_output","call_id":"c","output":[{"type":"input_text","text":"ok"},{"type":"input_image","image_url":"https://x/a.png"}]}]}`,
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
		encoded, err := json.Marshal(wire)
		if err != nil {
			t.Fatalf("wire encoding failed: %v\ninput %q", err, body)
		}
		// The strict encoder: every raw value the decoder kept must be
		// writable, duplicate member names included.
		if !jsontext.Value(encoded).IsValid() {
			t.Fatalf("invalid JSON %q from %q", encoded, body)
		}
	})
}

// FuzzRequestReencode checks the gateway fixed point: whatever DecodeRequest
// accepts re-encodes, and a second decode/encode of that output is
// byte-identical.
func FuzzRequestReencode(f *testing.F) {
	for _, seed := range []string{
		`{"model":"m","input":[{"role":"system","content":"s"},{"role":"developer","content":"d"},{"role":"user","content":[{"type":"input_text","text":"hi"},{"type":"input_image","image_url":"data:image/png;base64,YQ==","detail":"high"}]},{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"one"},{"type":"summary_text","text":"two"}],"encrypted_content":"ZW5j"},{"type":"function_call","id":"fc_1","call_id":"c1","name":"f","arguments":"{\"a\":1}"},{"type":"function_call","call_id":"c2","name":"g","arguments":"{\"b\":","status":"incomplete"},{"type":"function_call_output","call_id":"c1","output":"ok"}],"tools":[{"type":"function","name":"f","parameters":{"type":"object"},"strict":true,"x":1}],"tool_choice":{"type":"function","name":"f"},"reasoning":{"effort":"high"},"text":{"verbosity":"low","format":{"type":"json_schema","name":"o","schema":{"type":"object"},"strict":true}}}`,
		`{"model":"m","input":"hi","tools":[{"type":"web_search"},{"type":"function","name":"f","parameters":{"type":"object"}}],"tool_choice":{"type":"web_search"},"text":{"format":{"type":"json_object"}},"include":[],"store":true,"previous_response_id":"resp_p"}`,
		`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","strict":true},{"type":"function","name":"g","strict":false}],"tool_choice":"none","parallel_tool_calls":true,"max_tool_calls":3,"service_tier":"flex","user":"u","safety_identifier":"s","prompt_cache_key":"p"}`,
		`{"model":"m","input":"hi","reasoning":{"summary":"detailed"},"metadata":{"k":"v"},"stream":true,"unknown":{"a":[1,2,{"b":null}]}}`,
		`{"model":"m","input":[{"type":"reasoning","id":"rs_1","content":[{"type":"reasoning_text","text":"t"}],"encrypted_content":"ZW5j"}],"store":false}`,
		`{"model":"m","input":"hi","temperature":0,"top_p":1,"max_output_tokens":16,"text":{"format":{"type":"text"}}}`,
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
		once := encodeWire(t, req)
		if !jsontext.Value(once).IsValid() {
			t.Fatalf("invalid JSON %q from %q", once, body)
		}
		again, err := DecodeRequest(once)
		if err != nil {
			t.Fatalf("gateway cannot re-decode its own output: %v\ninput %q\noutput %q", err, body, once)
		}
		twice := encodeWire(t, again)
		if string(once) != string(twice) {
			t.Fatalf("not a fixed point\ninput %q\nonce  %q\ntwice %q", body, once, twice)
		}
	})
}
