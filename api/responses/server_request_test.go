package responses

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// decodeErr is the Param of DecodeRequest's error, "" when it accepted the
// body or the error is not an invalid-request one.
func decodeErr(t *testing.T, body string) (*fantasy.Request, string) {
	t.Helper()
	req, err := DecodeRequest([]byte(body))
	if err == nil {
		return req, ""
	}
	var fe *fantasy.Error
	if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest {
		t.Fatalf("DecodeRequest(%s): %v is not an invalid-request error", body, err)
	}
	return nil, fe.Param
}

func TestDecodeRequestRoundTrip(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","input":"hi"}`,
		`{"model":"m","instructions":"be brief","input":[{"role":"user","content":"hi"},{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_text","text":"b"}]}]}`,
		`{"model":"m","input":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"sure","annotations":[]}]},{"type":"function_call","call_id":"c1","name":"f","arguments":"{\"a\":1}"},{"type":"function_call_output","call_id":"c1","output":"ok"}],"tools":[{"type":"function","name":"f","parameters":{"type":"object"},"strict":false}],"tool_choice":"auto"}`,
		`{"model":"m","input":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"one"}],"encrypted_content":"enc"},{"role":"assistant","content":[{"type":"output_text","text":"hi"}]}],"reasoning":{"effort":"high","summary":"auto"},"include":["reasoning.encrypted_content"],"store":false}`,
		`{"model":"m","input":"hi","max_output_tokens":16,"temperature":0.5,"top_p":1,"parallel_tool_calls":true,"store":true,"previous_response_id":"resp_1","metadata":{"k":"v"},"stream":true,"unknown":[1],"user":"u","safety_identifier":"s","prompt_cache_key":"p","service_tier":"auto","max_tool_calls":3}`,
		`{"model":"m","input":"hi","temperature":null,"top_p":null,"max_output_tokens":null,"parallel_tool_calls":null,"tool_choice":null,"store":null,"metadata":null,"reasoning":null,"include":null,"previous_response_id":null,"stream":null}`,
		`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","description":"d"},{"type":"web_search","search_context_size":"medium","user_location":{"type":"approximate"}}],"tool_choice":{"type":"web_search"}}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://x.test/a.png","detail":"low"},{"type":"input_text","text":"see"}]}]}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,YQ=="},{"type":"input_file","file_url":"https://x.test/a.pdf"},{"type":"input_file","file_data":"data:application/pdf;base64,YQ==","filename":"a.pdf"}]}]}`,
		`{"model":"m","input":"hi","text":{"format":{"type":"text"}}}`,
	} {
		t.Run(body[:min(60, len(body))], func(t *testing.T) {
			req, param := decodeErr(t, body)
			if param != "" {
				t.Fatalf("rejected: %s", param)
			}
			var want map[string]any
			if err := json.Unmarshal([]byte(body), &want); err != nil {
				t.Fatal(err)
			}
			asClientSends(want)
			sent, _ := json.Marshal(want)
			sameJSON(t, string(encodeWire(t, req)), string(sent))
			// The gateway's own output decodes to the same request.
			again, param := decodeErr(t, string(encodeWire(t, req)))
			if param != "" || again.Model != req.Model || again.Messages[0].Text() != req.Messages[0].Text() || len(again.Tools) != len(req.Tools) {
				t.Fatalf("re-decode differs: %v %v", param, again)
			}
		})
	}
}

func TestDecodeRequestMaps(t *testing.T) {
	req, param := decodeErr(t, `{"model":"m","instructions":"i","input":[{"role":"developer","content":"d"},{"role":"system","content":"s"},{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,YQ==","detail":"high"},{"type":"input_file","file_data":"data:application/pdf;base64,YQ=="}]},{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"one"},{"type":"summary_text","text":"two"}],"encrypted_content":"ZW5j"},{"type":"function_call","id":"fc_1","call_id":"c1","name":"f","arguments":"not json"},{"type":"function_call","call_id":"c2","name":"g","arguments":"{\"b\":","status":"incomplete"},{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"ok"}]},{"type":"function_call_output","call_id":"c2","output":""}],"tools":[{"type":"function","name":"f","x":1}],"reasoning":{"effort":"ultra","summary":"concise"},"text":{"verbosity":"low","format":{"type":"json_schema","name":"o","schema":{"type":"object"},"strict":true}},"store":true,"service_tier":"flex"}`)
	if param != "" {
		t.Fatal(param)
	}
	if len(req.System) != 3 || req.System[0].Text != "i" || req.System[1].Text != "d" || req.System[2].Text != "s" {
		t.Errorf("system: %+v", req.System)
	}
	if len(req.Messages) != 3 || req.Messages[0].Role != fantasy.RoleUser || req.Messages[1].Role != fantasy.RoleAssistant || req.Messages[2].Role != fantasy.RoleTool {
		t.Fatalf("messages: %+v", req.Messages)
	}
	files := 0
	for _, p := range req.Messages[0].Parts {
		if p.Kind == fantasy.PartFile {
			files++
			if p.File.MediaType == "image/png" && p.File.Detail != "high" || p.File.MediaType == "application/pdf" && (p.File.Name != "" || len(p.File.Data) != 1) {
				t.Errorf("file: %+v", p.File)
			}
		}
	}
	if files != 2 {
		t.Errorf("got %d files", files)
	}
	assistant := req.Messages[1].Parts
	if len(assistant) != 3 || assistant[0].Kind != fantasy.PartReasoning || assistant[1].Kind != fantasy.PartToolCall || assistant[2].Kind != fantasy.PartToolCall {
		t.Fatalf("assistant: %+v", assistant)
	}
	r := assistant[0].Reasoning
	if r.ID != "rs_1" || string(r.Encrypted) != "ZW5j" || r.Text != "one\n\ntwo" || r.Producer != fantasy.ProducerOf(API, "m") {
		t.Errorf("reasoning: %+v", r)
	}
	c1, c2 := assistant[1].ToolCall, assistant[2].ToolCall
	if c1.ID != "c1" || c1.ItemID != "fc_1" || !c1.Invalid || string(c1.Input) != `"not json"` {
		t.Errorf("call 1: %+v", c1)
	}
	if c2.Invalid != true || string(c2.Input) != `"{\"b\":"` {
		t.Errorf("call 2: %+v", c2)
	}
	if len(req.Messages[2].Parts) != 2 || req.Messages[2].Parts[0].ToolResult.CallID != "c1" || req.Messages[2].Parts[1].ToolResult.Parts[0].Text != "" {
		t.Errorf("tool results: %+v", req.Messages[2].Parts)
	}
	opts, _ := fantasy.OptionFor[*Options](req)
	if opts.Effort != "ultra" || opts.ReasoningSummary != "concise" || opts.PreviousResponseID != "" || opts.ServiceTier != "flex" || opts.Verbosity != "low" || !*opts.Store || *opts.StrictOutput != true || opts.StrictTools != nil {
		t.Errorf("options: %+v", opts)
	}
	if req.Reasoning != nil || req.Output == nil || req.Output.Name != "o" {
		t.Errorf("reasoning/output: %+v %+v", req.Reasoning, req.Output)
	}
	if req.Tools[0].Extra["x"] == nil {
		t.Errorf("tool extra: %+v", req.Tools[0])
	}
	// The id of a function_call and the status of an item do not go back.
	wire := string(encodeWire(t, req))
	if strings.Contains(wire, `"fc_1"`) || strings.Contains(wire, `"status"`) || !strings.Contains(wire, `"effort":"ultra"`) || !strings.Contains(wire, `"text":{"format":{"type":"json_schema","name":"o","schema":{"type":"object"},"strict":true},"verbosity":"low"}`) {
		t.Errorf("wire: %s", wire)
	}
}

func TestDecodeRequestRejects(t *testing.T) {
	for _, tc := range []struct{ body, param string }{
		{`null`, ""},
		{`[]`, ""},
		{`{"model":"m"}`, "input"},
		{`{"model":"m","input":[]}`, "input"},
		{`{"model":"m","input":""}`, "input"},
		{`{"model":"m","input":null}`, "input"},
		{`{"model":"m","input":[{}]}`, "input[0].type"},
		{`{"model":"m","input":[{"role":"user"}]}`, "input[0].content"},
		{`{"model":"m","input":[{"role":"user","content":[]}]}`, "input[0].content"},
		{`{"model":"m","input":[{"role":"robot","content":"x"}]}`, "input[0].role"},
		{`{"model":"m","input":[{"role":"user","content":"x","name":"n"}]}`, "input[0].name"},
		{`{"model":"m","input":[{"type":"web_search_call","id":"ws_1"}]}`, "input[0].type"},
		{`{"model":"m","input":[{"type":"function_call","name":"f","arguments":"{}"}]}`, "input[0].call_id"},
		{`{"model":"m","input":[{"type":"function_call","call_id":"c","arguments":"{}"}]}`, "input[0].name"},
		{`{"model":"m","input":[{"type":"function_call_output","output":"x"}]}`, "input[0].call_id"},
		{`{"model":"m","input":[{"role":"user","content":[{"type":"refusal","refusal":"no"}]}]}`, "input[0].content[0].type"},
		{`{"model":"m","input":[{"role":"assistant","content":[{"type":"refusal","refusal":"no"}]}]}`, "input[0].content[0].type"},
		{`{"model":"m","input":[{"role":"user","content":[{"type":"input_audio","data":"x"}]}]}`, "input[0].content[0].type"},
		{`{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"x","logprobs":1}]}]}`, "input[0].content[0].logprobs"},
		{`{"model":"m","input":[{"role":"user","content":[{"type":"input_image","file_id":"file-1"}]}]}`, "input[0].content[0].image_url"},
		{`{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_id":"file-1"}]}]}`, "input[0].content[0]"},
		{`{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_data":"data:text/plain;base64,YQ=="}]}]}`, "input[0].content[0].file_data"},
		{`{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:application/pdf;base64,YQ=="}]}]}`, "input[0].content[0].image_url"},
		{`{"model":"m","input":[{"role":"assistant","content":[{"type":"input_image","image_url":"https://x.test/a.png"}]}]}`, "input[0].content[0].type"},
		{`{"model":"m","input":[{"role":"system","content":[{"type":"input_image","image_url":"https://x.test/a.png"}]}]}`, "input[0].content"},
		{`{"model":"m","input":[{"role":"system","content":""}]}`, "input[0].content"},
		{`{"model":"m","input":[{"type":"reasoning","id":"rs_1","summary":[]}]}`, "input[0].encrypted_content"},
		{`{"model":"m","store":false,"input":[{"type":"reasoning","id":"rs_1","summary":[]}],"previous_response_id":"resp_p"}`, "input[0].encrypted_content"},
		{`{"model":"m","input":[{"type":"reasoning","id":"rs_1","content":[{"type":"reasoning_text","text":"t"}]}]}`, "input[0].encrypted_content"},
		{`{"model":"m","input":[{"type":"reasoning","summary":[{"type":"reasoning_text","text":"t"}]}]}`, "input[0].summary[0].type"},
		{`{"model":"","input":"hi"}`, "model"},
		{`{"input":"hi"}`, "model"},
		{`{"model":"m","input":"hi","max_output_tokens":15}`, "max_output_tokens"},
		{`{"model":"m","input":"hi","max_output_tokens":1.5}`, "max_output_tokens"},
		{`{"model":"m","input":"hi","temperature":2.5}`, "temperature"},
		{`{"model":"m","input":"hi","temperature":-1}`, "temperature"},
		{`{"model":"m","input":"hi","top_p":1.5}`, "top_p"},
		{`{"model":"m","input":"hi","temperature":"0.5"}`, "temperature"},
		{`{"model":"m","input":"hi","stream":"yes"}`, "stream"},
		{`{"model":"m","input":"hi","metadata":"x"}`, "metadata"},
		{`{"model":"m","input":"hi","tools":{"a":1}}`, "tools"},
		{`{"model":"m","input":"hi","tools":[{"type":"function"}]}`, "tools[0].name"},
		{`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":[]}]}`, "tools[0].parameters"},
		{`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","strict":"yes"}]}`, "tools[0].strict"},
		{`{"model":"m","input":"hi","tool_choice":"sometimes"}`, "tool_choice"},
		{`{"model":"m","input":"hi","tool_choice":{"type":"function"}}`, "tool_choice.name"},
		{`{"model":"m","input":"hi","tool_choice":{"type":"function","name":"f","x":1}}`, "tool_choice.x"},
		{`{"model":"m","input":"hi","tool_choice":{"name":"f"}}`, "tool_choice"},
		{`{"model":"m","input":"hi","tool_choice":[]}`, "tool_choice"},
		{`{"model":"m","input":"hi","reasoning":{"effort":"high","budget":1}}`, "reasoning.budget"},
		{`{"model":"m","input":"hi","reasoning":{"summary":"always"}}`, "reasoning.summary"},
		{`{"model":"m","input":"hi","reasoning":{"effort":5}}`, "reasoning.effort"},
		{`{"model":"m","input":"hi","text":{"format":{"type":"json_schema","name":"o","schema":[]}}}`, "text.format.schema"},
		{`{"model":"m","input":"hi","text":{"format":{"type":"json_schema","name":"o","schema":{"type":"object"},"strict":"yes"}}}`, "text.format.strict"},
		{`{"model":"m","input":"hi","text":{"verbosity":3}}`, "text.verbosity"},
		{`{"model":"m","input":"hi","include":["a",1]}`, "include[1]"},
		{`{"model":"m","input":"hi","include":"a"}`, "include"},
		{`{"model":"m","input":[{"role":"user","content":"x"},{"role":"assistant","content":"y"}],"previous_response_id":"resp_p"}`, "previous_response_id"},
		{`{"model":"m","input":"hi","service_tier":[]}`, "service_tier"},
	} {
		req, param := decodeErr(t, tc.body)
		if req != nil || param != tc.param {
			t.Errorf("DecodeRequest(%s) = %v, %q; want param %q", tc.body, req, param, tc.param)
		}
	}
	// Trailing data and non-JSON bodies.
	for _, body := range []string{`{"model":"m","input":"hi"} {}`, `{"model":"m","input":"hi"`} {
		if _, err := DecodeRequest([]byte(body)); err == nil || fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
			t.Errorf("DecodeRequest(%s) = %v", body, err)
		}
	}
}

// TestDecodeRequestRawLists covers what stays raw because fantasy cannot
// model it: tools in an order the client would change or with mixed
// strict, an empty tools list, a tool_choice the client would omit or
// cannot name, a text format it cannot model, and a function tool's
// parameters default.
func TestDecodeRequestRawLists(t *testing.T) {
	tools := `"tools":[{"type":"web_search"},{"type":"function","name":"f","parameters":{"type":"object"}}]`
	req, param := decodeErr(t, `{"model":"m","input":"hi",`+tools+`}`)
	if param != "" || req.Extra["tools"] == nil || len(req.Tools) != 1 || len(fantasyTools(req)) != 1 {
		t.Fatalf("built-in before function: %q %+v", param, req.Extra)
	}
	req, param = decodeErr(t, `{"model":"m","input":"hi","tools":[{"type":"function","name":"f","strict":true},{"type":"function","name":"g","strict":false}]}`)
	if param != "" || req.Extra["tools"] == nil || len(req.Tools) != 2 {
		t.Fatalf("mixed strict: %q %+v", param, req.Extra)
	}
	req, param = decodeErr(t, `{"model":"m","input":"hi","tools":[{"type":"function","name":"f","strict":null},{"type":"function","name":"g"}]}`)
	if param != "" || req.Extra != nil {
		t.Fatalf("null and absent strict agree: %q %+v", param, req.Extra)
	}
	req, param = decodeErr(t, `{"model":"m","input":"hi","tools":[]}`)
	if param != "" || string(req.Extra["tools"]) != "[]" {
		t.Fatalf("empty tools: %q %+v", param, req.Extra)
	}
	req, param = decodeErr(t, `{"model":"m","input":"hi","tools":[{"type":"function","name":"f"}],"tool_choice":"none"}`)
	if param != "" || req.Extra != nil || req.ToolChoice.Mode != fantasy.ToolNone {
		t.Fatalf("tool_choice none with tools: %q %+v", param, req)
	}
	req, param = decodeErr(t, `{"model":"m","input":"hi","tool_choice":"auto"}`)
	if param != "" || string(req.Extra["tool_choice"]) != `"auto"` {
		t.Fatalf("tool_choice without tools: %q %+v", param, req.Extra)
	}
	req, param = decodeErr(t, `{"model":"m","input":"hi","tools":[{"type":"function","name":"f"}],"tool_choice":{"type":"function","name":"f"}}`)
	if param != "" || req.Extra != nil || req.ToolChoice.Mode != fantasy.ToolNamed || req.ToolChoice.Name != "f" {
		t.Fatalf("named tool_choice: %q %+v", param, req.ToolChoice)
	}
	req, param = decodeErr(t, `{"model":"m","input":"hi","text":{"format":{"type":"json_object"}}}`)
	if param != "" || req.Output != nil || string(req.Extra["text"]) != `{"format":{"type":"json_object"}}` {
		t.Fatalf("json_object: %q %+v", param, req.Extra)
	}
	req, param = decodeErr(t, `{"model":"m","input":"hi","text":{"format":{"type":"json_schema","name":"o","description":"d","schema":{"type":"object"}},"verbosity":"low"}}`)
	if param != "" || req.Output == nil || req.Extra["text"] == nil || string(req.Extra["text"]) != `{"format":{"type":"json_schema","name":"o","description":"d","schema":{"type":"object"}},"verbosity":"low"}` {
		t.Fatalf("description: %q %+v", param, req.Extra)
	}
	// A summary without an effort turns reasoning on, and the client asks
	// for the encrypted content stateless replay needs.
	req, param = decodeErr(t, `{"model":"m","input":"hi","reasoning":{"summary":"detailed"}}`)
	if param != "" || req.Reasoning == nil {
		t.Fatalf("summary only: %q %+v", param, req.Reasoning)
	}
	wire := string(encodeWire(t, req))
	if !strings.Contains(wire, `"reasoning":{"summary":"detailed"}`) || !strings.Contains(wire, `"include":["reasoning.encrypted_content"]`) {
		t.Errorf("wire: %s", wire)
	}
	req, param = decodeErr(t, `{"model":"m","input":"hi","reasoning":{"effort":"none"}}`)
	if param != "" || strings.Contains(string(encodeWire(t, req)), `"include"`) {
		t.Errorf("effort none: %q %s", param, encodeWire(t, req))
	}
}

// asClientSends rewrites a request body the way the client encodes the
// request DecodeRequest makes of it: the client's own representation
// choices, which change no meaning. They are documented on DecodeRequest.
func asClientSends(body map[string]any) {
	if s, ok := body["input"].(string); ok {
		body["input"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": PartInputText, "text": s}}}}
	}
	if body["store"] == nil {
		body["store"] = false // the client's default: history is replayed statelessly
	}
	if tm, ok := body["text"].(map[string]any); ok {
		if fm, ok := tm["format"].(map[string]any); ok && fm["type"] == "text" {
			delete(tm, "format") // the default format asks for nothing
		}
		if len(tm) == 0 {
			delete(body, "text")
		}
	}
	for _, it := range body["input"].([]any) {
		m := it.(map[string]any)
		if m["type"] == nil && m["role"] == "assistant" {
			m["type"] = ItemMessage
		}
		if s, ok := m["content"].(string); ok {
			typ := PartInputText
			if m["role"] == "assistant" {
				typ = PartOutputText
			}
			m["content"] = []any{map[string]any{"type": typ, "text": s}}
		}
		for _, p := range anySlice(m["content"]) {
			pm := p.(map[string]any)
			delete(pm, "annotations") // output, not history
			delete(pm, "detail")      // the client's file part has no detail
		}
	}
	for _, tl := range anySlice(body["tools"]) {
		tm := tl.(map[string]any)
		if tm["type"] == "function" && tm["parameters"] == nil {
			tm["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
		}
	}
}

func anySlice(v any) []any {
	a, _ := v.([]any)
	return a
}

func fantasyTools(req *fantasy.Request) []Tool {
	opts, _ := fantasy.OptionFor[*Options](req)
	return opts.Tools
}

func TestDecodeRequestFunctions(t *testing.T) {
	// A parallel call pair replays as the same two calls, in order.
	body := `{"model":"m","input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"c1","name":"f","arguments":"{\"a\":1}"},{"type":"function_call","call_id":"c2","name":"g","arguments":"{}"}],"tools":[{"type":"function","name":"f"},{"type":"function","name":"g"}],"tool_choice":{"type":"function","name":"g"}}`
	req, param := decodeErr(t, body)
	if param != "" {
		t.Fatal(param)
	}
	calls := req.Messages[1].ToolCalls()
	if len(calls) != 2 || calls[0].Name != "f" || calls[1].Name != "g" || string(calls[0].Input) != `{"a":1}` || string(calls[1].Input) != "{}" {
		t.Fatalf("calls: %+v", calls)
	}
	// A function tool without parameters is sent with an empty schema.
	wire := string(encodeWire(t, req))
	if !strings.Contains(wire, `"parameters":{"type":"object","properties":{}}`) || !strings.Contains(wire, `"tool_choice":{"type":"function","name":"g"}`) {
		t.Errorf("wire: %s", wire)
	}
	// The extra of a function tool travels with the tool.
	req, _ = decodeErr(t, `{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":{"type":"object"},"x_outer":{"y":1}}]}`)
	if !strings.Contains(string(encodeWire(t, req)), `"x_outer":{"y":1}`) {
		t.Errorf("outer extra lost: %s", encodeWire(t, req))
	}
}

func TestDecodeRequestNullScalars(t *testing.T) {
	req, param := decodeErr(t, `{"model":"m","input":"hi","instructions":null,"stream":null,"user":null}`)
	if param != "" || req.System != nil || len(req.Extra) != 0 {
		t.Fatalf("null scalars: %q %+v", param, req)
	}
}

// TestDecodeRequestFixedPointKeepsNames: a pass-through member whose name
// is a number-like string must survive a second decode of the encoder's
// own output. An earlier version converted the name after reading the
// value, so the map key was recycled decoder memory: "01" came back as
// "}1".
func TestDecodeRequestFixedPointKeepsNames(t *testing.T) {
	for _, in := range []string{
		`{"model":"m","input":"go","01":{"0":{"00":"0000"}}}`,
		`{"model":"m","input":"go","0":{"a":[1,{"b":2}]}}`,
		`{"model":"m","input":[{"type":"function_call","call_id":"c","name":"n","arguments":"{}"}],"1e3":1}`,
	} {
		req, err := DecodeRequest([]byte(in))
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		wire, err := NewRequest(req, nil)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		once, err := json.Marshal(wire)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		again, err := DecodeRequest(once)
		if err != nil {
			t.Fatalf("re-decode of own output %s: %v", once, err)
		}
		for want := range req.Extra {
			if _, ok := again.Extra[want]; !ok {
				t.Errorf("%s: lost member %q on re-decode: %s", in, want, once)
			}
		}
		wire2, err := NewRequest(again, nil)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		twice, err := json.Marshal(wire2)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		sameJSON(t, string(once), string(twice))
	}
}

// TestDecodeRequestRejectsRepeatedNames: a pass-through value holding a
// repeated member name cannot be written back out, so the decoder refuses
// it rather than accepting a request it cannot send.
func TestDecodeRequestRejectsRepeatedNames(t *testing.T) {
	for _, in := range []string{
		`{"model":"m","input":"go","x":{"a":1,"a":2}}`,
		`{"model":"m","input":"go","x":[{"":{},"":false}]}`,
		`{"model":"m","input":"go","x":{"a":{"b":1,"b":2}}}`,
	} {
		_, err := DecodeRequest([]byte(in))
		var fe *fantasy.Error
		if err == nil || !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest {
			t.Errorf("%s: err %v, want invalid_request", in, err)
		}
	}
}
