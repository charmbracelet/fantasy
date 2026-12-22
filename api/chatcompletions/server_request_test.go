package chatcompletions

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

func TestDecodeRequest(t *testing.T) {
	body := []byte(`{
		"model":"gpt-test","unknown":{"keep":true},
		"messages":[
			{"role":"system","content":"system"},
			{"role":"developer","content":[{"type":"text","text":"dev"}]},
			{"role":"user","content":[
				{"type":"text","text":"look"},
				{"type":"image_url","image_url":{"url":"https://example.com/a.png","detail":"high"}},
				{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ=="}},
				{"type":"input_audio","input_audio":{"data":"YQ==","format":"wav"}},
				{"type":"file","file":{"file_data":"data:application/pdf;base64,YQ==","filename":"a.pdf"}}
			]},
			{"role":"assistant","content":"answer","reasoning_content":"think","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"result"}
		],
		"tools":[{"type":"function","function":{"name":"f","description":"F","parameters":{"type":"object"},"strict":true}}],
		"tool_choice":{"type":"function","function":{"name":"f"}},
		"temperature":0.25,"top_p":0.75,"max_completion_tokens":123,
		"stop":"END","parallel_tool_calls":false,
		"stream":true,"stream_options":{"include_usage":true},
		"response_format":{"type":"json_schema","json_schema":{"name":"out","schema":{"type":"object"},"strict":true}}
	}`)
	r, err := decodeReq(body)
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "gpt-test" || r.MaxTokens != 123 || r.Stop[0] != "END" {
		t.Fatalf("scalars: %+v", r)
	}
	if len(extraOf(r)) != 1 || string(extraOf(r)["unknown"]) != `{"keep":true}` {
		t.Errorf("Extra = %v", extraOf(r))
	}
	o, ok := fantasy.OptionFor[*Options](r)
	if !ok || !o.MaxCompletionTokens || r.ParallelToolCalls == nil || *r.ParallelToolCalls || o.StrictTools == nil || !*o.StrictTools {
		t.Fatalf("options: %+v, %v", o, ok)
	}
	if r.ToolChoice.Mode != fantasy.ToolNamed || r.ToolChoice.Name != "f" || len(r.Tools) != 1 || r.Tools[0].Name != "f" {
		t.Fatalf("tools: %+v %+v", r.Tools, r.ToolChoice)
	}
	if r.Output == nil || r.Output.Name != "out" || !sameJSON(string(r.Output.Schema), `{"type":"object"}`) {
		t.Fatalf("output: %+v", r.Output)
	}
	if len(r.System) != 2 || len(r.Messages) != 3 {
		t.Fatalf("system/messages: %d %d", len(r.System), len(r.Messages))
	}
	user := r.Messages[0]
	if len(user.Parts) != 5 || user.Parts[1].File.URL != "https://example.com/a.png" || user.Parts[1].File.MediaType != "image/*" || user.Parts[2].File.MediaType != "image/png" || string(user.Parts[2].File.Data) != "a" {
		t.Fatalf("user parts: %+v", user.Parts)
	}
	if p := user.Parts[3]; p.Kind != fantasy.PartProvider || p.Provider == nil || !p.Provider.From(API, r.Model) || len(p.Provider.Data) == 0 {
		t.Errorf("audio part: %+v", p)
	}
	if p := user.Parts[4]; p.Kind != fantasy.PartFile || p.File.Name != "a.pdf" || p.File.MediaType != "application/pdf" || string(p.File.Data) != "a" {
		t.Errorf("file part: %+v", p)
	}
	assistant := r.Messages[1]
	if len(assistant.Parts) != 3 || assistant.Parts[0].Text != "answer" || assistant.Parts[1].Reasoning.Text != "think" || !assistant.Parts[1].Reasoning.From(API, r.Model) {
		t.Fatalf("assistant: %+v", assistant.Parts)
	}
	call := assistant.Parts[2].ToolCall
	if call.ID != "call_1" || call.Name != "f" || !sameJSON(string(call.Input), `{"x":1}`) || call.Invalid {
		t.Fatalf("call: %+v", call)
	}
	tool := r.Messages[2]
	if tool.Role != fantasy.RoleTool || tool.Parts[0].ToolResult.CallID != "call_1" || tool.Parts[0].ToolResult.Parts[0].Text != "result" {
		t.Fatalf("tool result: %+v", tool)
	}
}

func TestDecodeRequestReasoningAlias(t *testing.T) {
	r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"assistant","reasoning":"thought"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	parts := r.Messages[0].Parts
	if len(parts) != 1 || parts[0].Kind != fantasy.PartReasoning || parts[0].Reasoning == nil || parts[0].Reasoning.Text != "thought" {
		t.Fatalf("reasoning alias: %+v", parts)
	}
	if !parts[0].Reasoning.From(API, "m") {
		t.Errorf("producer %q", parts[0].Reasoning.Producer)
	}

	// Both fields present: reasoning_content wins cleanly.
	r, err = decodeReq([]byte(`{"model":"m","messages":[{"role":"assistant","reasoning":"alias","reasoning_content":"primary"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	parts = r.Messages[0].Parts
	if len(parts) != 1 || parts[0].Reasoning == nil || parts[0].Reasoning.Text != "primary" {
		t.Fatalf("both reasoning fields: %+v", parts)
	}
}

func TestDecodeRequestReasoningDetails(t *testing.T) {
	r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"assistant","reasoning_details":[{"type":"reasoning.text","text":"think","id":"r1"},{"type":"reasoning.encrypted","data":"c2ln","id":"r2"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	parts := r.Messages[0].Parts
	if len(parts) != 2 || parts[0].Reasoning.Text != "think" || parts[0].Reasoning.ID != "r1" || parts[1].Reasoning.ID != "r2" || string(parts[1].Reasoning.Encrypted) != "c2ln" {
		t.Fatalf("reasoning: %+v", parts)
	}
	for _, p := range parts {
		if !p.Reasoning.From(API, "m") {
			t.Errorf("producer %q", p.Reasoning.Producer)
		}
	}
}

func TestDecodeRequestRejects(t *testing.T) {
	for _, tc := range []struct {
		name, body, param string
	}{
		{"json", `{`, ""},
		{"model", `{"messages":[]}`, "model"},
		{"tool-id", `{"model":"m","messages":[{"role":"tool","content":"x"}]}`, "messages[0].tool_call_id"},
		{"calls-array", `{"model":"m","messages":[{"role":"assistant","tool_calls":{}}]}`, "messages[0].tool_calls"},
		{"call-function", `{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"x","function":{"arguments":1}}]}]}`, "messages[0].tool_calls[0]"},
		{"image-data", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:no"}}]}]}`, "messages[0].content[0]"},
		{"image-media", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:0/0;base64,"}}]}]}`, "messages[0].content[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeReq([]byte(tc.body))
			var fe *fantasy.Error
			if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest {
				t.Fatalf("error %T %v", err, err)
			}
			if tc.param != "" && !strings.Contains(fe.Param, tc.param) {
				t.Errorf("param %q, want %q", fe.Param, tc.param)
			}
		})
	}
}

func TestDecodeRequestOrphanToolResult(t *testing.T) {
	// A tool result whose call never appeared is history the gateway must
	// still forward; fantasy does not validate call/result pairing.
	r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"tool","tool_call_id":"ghost","content":"late"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Messages) != 1 || r.Messages[0].Parts[0].ToolResult.CallID != "ghost" {
		t.Fatalf("orphan result: %+v", r.Messages)
	}
}

func TestDecodeRequestDuplicateCallIDs(t *testing.T) {
	r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"a","arguments":"{}"}},{"id":"c","type":"function","function":{"name":"b","arguments":"{}"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	calls := r.Messages[0].Parts
	if len(calls) != 2 || calls[0].ToolCall.Name != "a" || calls[1].ToolCall.Name != "b" {
		t.Fatalf("duplicate ids: %+v", calls)
	}
	wire, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := appendRequest(nil, wire)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"name":"a"`) || !strings.Contains(string(got), `"name":"b"`) {
		t.Fatalf("re-encode dropped a duplicate id: %s", got)
	}
}

func TestDecodeRequestProviderPartsReplay(t *testing.T) {
	// Parts the neutral model cannot express (audio, a non-function call)
	// decode as provider parts and re-encode verbatim.
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"YQ==","format":"wav"}},{"type":"text","text":"hi"}]},` +
		`{"role":"assistant","tool_calls":[{"id":"c","type":"web_search","web_search":{"q":"x"}}]}` +
		`]}`)
	r, err := decodeReq(body)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := appendRequest(nil, wire)
	if err != nil {
		t.Fatal(err)
	}
	// Member order follows the wire structs (type first), not the input.
	for _, want := range []string{`{"type":"input_audio","input_audio":{"data":"YQ==","format":"wav"}}`, `{"type":"web_search","id":"c","web_search":{"q":"x"}}`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("re-encode missing %s: %s", want, got)
		}
	}
}

func TestDecodeRequestUnknownToolType(t *testing.T) {
	r, err := decodeReq([]byte(`{"model":"m","messages":[],"tools":[{"type":"web_search"}],"x":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(extraOf(r)["tools"]) != `[{"type":"web_search"}]` {
		t.Fatalf("tools passthrough: %s", extraOf(r)["tools"])
	}
}

// checkInvalidRequest asserts DecodeRequest rejects body with an
// ErrInvalidRequest whose Param equals param.
func checkInvalidRequest(t *testing.T, body, param string) *fantasy.Error {
	t.Helper()
	_, err := decodeReq([]byte(body))
	var fe *fantasy.Error
	if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest {
		t.Fatalf("DecodeRequest(%s) error = %T %v, want *fantasy.Error{Kind: ErrInvalidRequest}", body, err, err)
	}
	if fe.Param != param {
		t.Fatalf("DecodeRequest(%s) Param = %q, want %q", body, fe.Param, param)
	}
	return fe
}

func TestDecodeRequestNullAndBadScalars(t *testing.T) {
	r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":null,"top_p":null,"max_tokens":null,"max_completion_tokens":null,"parallel_tool_calls":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Temperature != nil || r.TopP != nil {
		t.Fatalf("null scalars became pointers: %v %v", r.Temperature, r.TopP)
	}
	o, ok := fantasy.OptionFor[*Options](r)
	if !ok || r.ParallelToolCalls != nil || o.MaxCompletionTokens {
		t.Fatalf("null options: %+v", o)
	}
	wire, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := encodeString(t, wire)
	for _, field := range []string{"temperature", "top_p", "max_tokens", "max_completion_tokens", "parallel_tool_calls"} {
		if strings.Contains(got, `"`+field+`"`) {
			t.Errorf("null %s re-encoded: %s", field, got)
		}
	}
	// A null max_completion_tokens must not erase a max_tokens or flip the
	// max_completion_tokens option.
	r, err = decodeReq([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":5,"max_completion_tokens":null}`))
	if err != nil {
		t.Fatal(err)
	}
	o, _ = fantasy.OptionFor[*Options](r)
	if r.MaxTokens != 5 || o.MaxCompletionTokens {
		t.Fatalf("null max_completion_tokens: MaxTokens=%d opts=%+v", r.MaxTokens, o)
	}
	for _, tc := range []struct{ body, param string }{
		{`{"model":"m","messages":[],"temperature":true}`, "temperature"},
		{`{"model":"m","messages":[],"temperature":"hot"}`, "temperature"},
		{`{"model":"m","messages":[],"top_p":false}`, "top_p"},
		{`{"model":"m","messages":[],"parallel_tool_calls":1}`, "parallel_tool_calls"},
		{`{"model":"m","messages":[],"parallel_tool_calls":"yes"}`, "parallel_tool_calls"},
		{`{"model":"m","messages":[],"max_tokens":1.5}`, "max_tokens"},
		{`{"model":"m","messages":[],"max_completion_tokens":"x"}`, "max_completion_tokens"},
	} {
		checkInvalidRequest(t, tc.body, tc.param)
	}
}

func TestDecodeRequestStrictSeparation(t *testing.T) {
	body := `{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"},"strict":true}}],"response_format":{"type":"json_schema","json_schema":{"name":"o","schema":{"type":"object"},"strict":false}}}`
	r, err := decodeReq([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	o, _ := fantasy.OptionFor[*Options](r)
	if o.StrictTools == nil || !*o.StrictTools || o.StrictOutput == nil || *o.StrictOutput {
		t.Fatalf("options: StrictTools=%v StrictOutput=%v", o.StrictTools, o.StrictOutput)
	}
	wire, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if wire.Tools[0].Function.Strict == nil || !*wire.Tools[0].Function.Strict {
		t.Errorf("tool strict: %v", wire.Tools[0].Function.Strict)
	}
	if wire.ResponseFormat.JSONSchema.Strict == nil || *wire.ResponseFormat.JSONSchema.Strict {
		t.Errorf("output strict: %v", wire.ResponseFormat.JSONSchema.Strict)
	}

	// response_format strict does not leak to tools, and back.
	r, err = decodeReq([]byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f","parameters":{}}}],"response_format":{"type":"json_schema","json_schema":{"name":"o","schema":{},"strict":true}}}`))
	if err != nil {
		t.Fatal(err)
	}
	o, _ = fantasy.OptionFor[*Options](r)
	if o.StrictTools != nil || o.StrictOutput == nil || !*o.StrictOutput {
		t.Fatalf("response strict leaked: StrictTools=%v StrictOutput=%v", o.StrictTools, o.StrictOutput)
	}
	wire, _ = NewRequest(r, nil)
	if wire.Tools[0].Function.Strict != nil {
		t.Errorf("tools got response_format strict: %v", *wire.Tools[0].Function.Strict)
	}
	if wire.ResponseFormat.JSONSchema.Strict == nil || !*wire.ResponseFormat.JSONSchema.Strict {
		t.Errorf("response_format strict lost")
	}

	// null strict leaves the option unset.
	r, err = decodeReq([]byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f","parameters":{},"strict":null}}],"response_format":{"type":"json_schema","json_schema":{"name":"o","schema":{},"strict":null}}}`))
	if err != nil {
		t.Fatal(err)
	}
	o, _ = fantasy.OptionFor[*Options](r)
	if o.StrictTools != nil || o.StrictOutput != nil {
		t.Fatalf("null strict set options: %v %v", o.StrictTools, o.StrictOutput)
	}
	wire, _ = NewRequest(r, nil)
	if wire.Tools[0].Function.Strict != nil || wire.ResponseFormat.JSONSchema.Strict != nil {
		t.Errorf("null strict encoded")
	}

	// Disagreeing tools strict keeps the raw tools list in Extra: the
	// converter has one switch, and Extra["tools"] wins over Request.Tools.
	for _, tools := range []string{
		`[{"type":"function","function":{"name":"a","parameters":{},"strict":true}},{"type":"function","function":{"name":"b","parameters":{},"strict":false}}]`,
		`[{"type":"function","function":{"name":"a","parameters":{}}},{"type":"function","function":{"name":"b","parameters":{},"strict":false}}]`,
		`[{"type":"function","function":{"name":"a","parameters":{},"strict":true}},{"type":"function","function":{"name":"b","parameters":{}}}]`,
		`[{"type":"function","function":{"name":"a","parameters":{},"strict":null}},{"type":"function","function":{"name":"b","parameters":{}}}]`,
	} {
		body := `{"model":"m","messages":[],"tools":` + tools + `}`
		r, err := decodeReq([]byte(body))
		if err != nil {
			t.Fatalf("mixed strict rejected: %v", err)
		}
		if string(extraOf(r)["tools"]) != tools {
			t.Fatalf("raw tools = %s, want %s", extraOf(r)["tools"], tools)
		}
		if len(r.Tools) != 2 {
			t.Fatalf("modeled tools = %d, want 2 for introspection", len(r.Tools))
		}
		o, _ := fantasy.OptionFor[*Options](r)
		if o.StrictTools != nil {
			t.Fatalf("mixed strict set StrictTools = %v", *o.StrictTools)
		}
		wantTools := `"tools":` + tools
		wire, err := NewRequest(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := encodeString(t, wire)
		if strings.Count(got, `"tools":`) != 1 || !strings.Contains(got, wantTools) {
			t.Fatalf("round trip changed tools:\n got %s\nwant %s", got, wantTools)
		}
		// Request.Tools is not authoritative when Extra["tools"] is set.
		r.Tools[0].Name = "changed"
		wire, err = NewRequest(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := encodeString(t, wire); !strings.Contains(got, wantTools) || strings.Contains(got, `"changed"`) {
			t.Fatalf("Request.Tools edit won over Extra[tools]: %s", got)
		}
	}
}

func TestDecodeRequestToolChoice(t *testing.T) {
	for _, tc := range []struct{ body, param string }{
		{`{"model":"m","messages":[],"tool_choice":"banana"}`, "tool_choice"},
		{`{"model":"m","messages":[],"tool_choice":"function"}`, "tool_choice"},
		{`{"model":"m","messages":[],"tool_choice":{"type":"allowed_tools","mode":"required","tools":[]}}`, "tool_choice"},
		{`{"model":"m","messages":[],"tool_choice":{"type":"function"}}`, "tool_choice"},
		{`{"model":"m","messages":[],"tool_choice":{"type":"function","function":{"name":""}}}`, "tool_choice"},
		{`{"model":"m","messages":[],"tool_choice":{"type":"function","function":{}}}`, "tool_choice"},
		{`{"model":"m","messages":[],"tool_choice":{"type":"function","function":{"name":"f","x":1}}}`, "tool_choice"},
		{`{"model":"m","messages":[],"tool_choice":{"type":"function","function":{"name":"f"},"x":1}}`, "tool_choice"},
		{`{"model":"m","messages":[],"tool_choice":42}`, "tool_choice"},
	} {
		checkInvalidRequest(t, tc.body, tc.param)
	}
	// null leaves the choice unset.
	r, err := decodeReq([]byte(`{"model":"m","messages":[],"tool_choice":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.ToolChoice != (fantasy.ToolChoice{}) || extraOf(r)["tool_choice"] != nil {
		t.Fatalf("null tool_choice: %+v %v", r.ToolChoice, extraOf(r))
	}

	// required/auto with only non-function tools stays in Extra so the
	// converter does not drop it.
	for _, mode := range []string{"required", "auto"} {
		body := `{"model":"m","messages":[],"tools":[{"type":"web_search_preview"}],"tool_choice":"` + mode + `"}`
		r, err := decodeReq([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Tools) != 0 || !sameJSON(string(extraOf(r)["tool_choice"]), `"`+mode+`"`) {
			t.Fatalf("%s builtin: tools=%d extra=%v", mode, len(r.Tools), extraOf(r))
		}
		wire, err := NewRequest(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := encodeString(t, wire)
		if !strings.Contains(got, `"tool_choice":"`+mode+`"`) || !strings.Contains(got, `"tools":[{"type":"web_search_preview"}]`) {
			t.Errorf("%s builtin re-encode: %s", mode, got)
		}
	}
	// With a function tool the modeled choice is kept and no Extra shadows it.
	r, err = decodeReq([]byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f","parameters":{}}}],"tool_choice":"required"}`))
	if err != nil {
		t.Fatal(err)
	}
	if extraOf(r)["tool_choice"] != nil {
		t.Fatalf("modeled choice duplicated in Extra: %v", extraOf(r))
	}
	wire, _ := NewRequest(r, nil)
	if got := encodeString(t, wire); !strings.Contains(got, `"tool_choice":"required"`) {
		t.Errorf("modeled required dropped: %s", got)
	}
	// A named choice without function tools also survives via Extra.
	r, err = decodeReq([]byte(`{"model":"m","messages":[],"tool_choice":{"type":"function","function":{"name":"x"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.ToolChoice.Mode != fantasy.ToolNamed || r.ToolChoice.Name != "x" || extraOf(r)["tool_choice"] == nil {
		t.Fatalf("named without tools: %+v %v", r.ToolChoice, extraOf(r))
	}
	wire, _ = NewRequest(r, nil)
	if got := encodeString(t, wire); !strings.Contains(got, `"tool_choice":{"type":"function","function":{"name":"x"}}`) {
		t.Errorf("named without tools dropped: %s", got)
	}
}

func TestDecodeRequestImageDetail(t *testing.T) {
	body := `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/a.png","detail":"high"}},{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ==","detail":"low"}}]}]}`
	r, err := decodeReq([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	parts := r.Messages[0].Parts
	if len(parts) != 2 || parts[0].File.Detail != "high" || parts[1].File.Detail != "low" {
		t.Fatalf("detail lost: %+v", parts)
	}
	wire, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := encodeString(t, wire)
	if !strings.Contains(got, `"detail":"high"`) || !strings.Contains(got, `"detail":"low"`) {
		t.Fatalf("detail not re-encoded: %s", got)
	}
	// Client-set detail is sent too.
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{{Kind: fantasy.PartFile, File: &fantasy.File{MediaType: "image/png", URL: "https://x/a.png", Detail: "low"}}}}}}
	wire, err = NewRequest(req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := encodeString(t, wire); !strings.Contains(got, `"detail":"low"`) {
		t.Fatalf("client detail not sent: %s", got)
	}
}

func TestDecodeRequestRejectsLossyMessages(t *testing.T) {
	for _, tc := range []struct {
		name, body, param, role string
	}{
		{"refusal", `{"model":"m","messages":[{"role":"assistant","content":null,"refusal":"nope"}]}`, "messages[0].refusal", "assistant"},
		{"name", `{"model":"m","messages":[{"role":"user","content":"q","name":"alice"}]}`, "messages[0].name", "user"},
		{"annotations", `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}],"annotations":[{"type":"url_citation","url":"https://x"}]}]}`, "messages[0].annotations", "assistant"},
		{"function_call", `{"model":"m","messages":[{"role":"assistant","content":null,"function_call":{"name":"f","arguments":"{}"}}]}`, "messages[0].function_call", "assistant"},
		{"refusal-part", `{"model":"m","messages":[{"role":"assistant","content":[{"type":"refusal","refusal":"no"}]}]}`, "messages[0].content", "assistant"},
		{"system-image", `{"model":"m","messages":[{"role":"system","content":[{"type":"image_url","image_url":{"url":"https://x/a.png"}},{"type":"text","text":"s"}]}]}`, "messages[0].content", "system"},
		{"developer-image", `{"model":"m","messages":[{"role":"developer","content":[{"type":"image_url","image_url":{"url":"https://x/a.png"}}]}]}`, "messages[0].content", "developer"},
		{"assistant-image", `{"model":"m","messages":[{"role":"assistant","content":[{"type":"image_url","image_url":{"url":"https://x/a.png"}}]}]}`, "messages[0].content", "assistant"},
		{"user-tool_calls", `{"model":"m","messages":[{"role":"user","content":"hi","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`, "messages[0].tool_calls", "user"},
		{"tool-reasoning", `{"model":"m","messages":[{"role":"tool","tool_call_id":"c","content":"ok","reasoning_content":"r"}]}`, "messages[0].reasoning_content", "tool"},
		{"tool-reasoning-alias", `{"model":"m","messages":[{"role":"tool","tool_call_id":"c","content":"ok","reasoning":"r"}]}`, "messages[0].reasoning", "tool"},
		{"assistant-tool_call_id", `{"model":"m","messages":[{"role":"assistant","content":"hi","tool_call_id":"zz"}]}`, "messages[0].tool_call_id", "assistant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fe := checkInvalidRequest(t, tc.body, tc.param)
			if !strings.Contains(fe.Message, tc.role) {
				t.Errorf("message %q does not name role %q", fe.Message, tc.role)
			}
			member := strings.TrimPrefix(tc.param, "messages[0].")
			if !strings.Contains(fe.Message, member) {
				t.Errorf("message %q does not name member %q", fe.Message, member)
			}
		})
	}
}

func TestDecodeRequestHoistsSystem(t *testing.T) {
	r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"developer","content":"dev"},{"role":"system","content":"sys"},{"role":"user","content":"u"},{"role":"system","content":"late"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.System) != 3 || r.System[0].Text != "dev" || r.System[1].Text != "sys" || r.System[2].Text != "late" {
		t.Fatalf("system parts: %+v", r.System)
	}
	if len(r.Messages) != 1 || r.Messages[0].Role != fantasy.RoleUser {
		t.Fatalf("messages: %+v", r.Messages)
	}
	wire, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire.Messages) != 2 || wire.Messages[0].Role != RoleSystem || wire.Messages[1].Role != RoleUser {
		t.Fatalf("encoded messages: %+v", wire.Messages)
	}
	if len(wire.Messages[0].Content.Parts) != 3 || wire.Messages[0].Content.Parts[0].Text != "dev" || wire.Messages[0].Content.Parts[1].Text != "sys" || wire.Messages[0].Content.Parts[2].Text != "late" {
		t.Fatalf("encoded system content: %+v", wire.Messages[0].Content)
	}
}

func TestDecodeRequestToolValidation(t *testing.T) {
	for _, tools := range []string{
		`[{}]`,
		`[{"type":"function"}]`,
		`[{"type":"function","function":null}]`,
		`[{"type":"function","function":{}}]`,
		`[{"type":"function","function":{"name":""}}]`,
		`[1]`,
		`["x"]`,
		`[{"type":"function","function":{"name":"f","parameters":[]}}]`,
		`[{"type":"function","function":{"name":"f","parameters":"x"}}]`,
		`[{"type":"function","function":{"name":"f","strict":1}}]`,
	} {
		checkInvalidRequest(t, `{"model":"m","messages":[],"tools":`+tools+`}`, "tools")
	}
	for _, function := range []string{
		`{"name":"f"}`,
		`{"name":"f","parameters":null}`,
	} {
		r, err := decodeReq([]byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":` + function + `}]}`))
		if err != nil {
			t.Fatalf("%s: %v", function, err)
		}
		if len(r.Tools) != 1 || r.Tools[0].Name != "f" || !sameJSON(string(r.Tools[0].Schema), `{"type":"object"}`) {
			t.Fatalf("%s: tool %+v", function, r.Tools)
		}
		wire, err := NewRequest(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := encodeString(t, wire); !strings.Contains(got, `"parameters":{"type":"object"}`) {
			t.Errorf("%s: default parameters missing: %s", function, got)
		}
	}
}

func TestDecodeRequestToolsPassthrough(t *testing.T) {
	// Inner function extras have no carrier and are dropped; they must not
	// force raw tools passthrough that would shadow Request.Tools.
	r, err := decodeReq([]byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f","parameters":{},"x":1}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if extraOf(r)["tools"] != nil || len(r.Tools) != 1 {
		t.Fatalf("inner extra: tools=%d extra=%v", len(r.Tools), extraOf(r))
	}
	r.Tools = nil
	wire, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := encodeString(t, wire); strings.Contains(got, `"tools"`) {
		t.Fatalf("gateway tool edit shadowed by Extra[tools]: %s", got)
	}

	// Outer tool members travel per tool in ToolSpec.Extra.
	r, err = decodeReq([]byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f","parameters":{}},"x_outer":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if extraOf(r)["tools"] != nil || len(r.Tools) != 1 || r.Tools[0].Extra["x_outer"] == nil {
		t.Fatalf("outer extra: tools=%+v extra=%v", r.Tools, extraOf(r))
	}
	wire, _ = NewRequest(r, nil)
	if got := encodeString(t, wire); !strings.Contains(got, `"x_outer":1`) {
		t.Fatalf("outer extra dropped: %s", got)
	}

	// A non-function tool keeps the raw list in Extra; mixed lists too.
	r, err = decodeReq([]byte(`{"model":"m","messages":[],"tools":[{"type":"web_search"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 0 || extraOf(r)["tools"] == nil {
		t.Fatalf("foreign tool: tools=%d extra=%v", len(r.Tools), extraOf(r))
	}
	r, err = decodeReq([]byte(`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f","parameters":{}}},{"type":"web_search"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 1 || extraOf(r)["tools"] == nil {
		t.Fatalf("mixed tools: tools=%d extra=%v", len(r.Tools), extraOf(r))
	}
}

func TestDecodeRequestRejectsEmptyContent(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","messages":[{"role":"user","content":[]}]}`,
		`{"model":"m","messages":[{"role":"user","content":""}]}`,
		`{"model":"m","messages":[{"role":"user","content":null}]}`,
		`{"model":"m","messages":[{"role":"user"}]}`,
		`{"model":"m","messages":[{"role":"system","content":""}]}`,
		`{"model":"m","messages":[{"role":"system","content":null}]}`,
		`{"model":"m","messages":[{"role":"developer","content":[]}]}`,
		`{"model":"m","messages":[{"role":"tool","tool_call_id":"c"}]}`,
		`{"model":"m","messages":[{"role":"assistant","content":null}]}`,
		`{"model":"m","messages":[{"role":"assistant","content":""}]}`,
	} {
		checkInvalidRequest(t, body, "messages[0].content")
	}
	// Assistant content:null is valid when tool calls carry the message.
	r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Messages) != 1 || len(r.Messages[0].Parts) != 1 || r.Messages[0].Parts[0].Kind != fantasy.PartToolCall {
		t.Fatalf("assistant tool calls: %+v", r.Messages)
	}
}

func TestDecodeRequestStopRejectsNonStrings(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","messages":[],"stop":["a",1]}`,
		`{"model":"m","messages":[],"stop":["a",null]}`,
	} {
		fe := checkInvalidRequest(t, body, "stop")
		if !strings.Contains(fe.Message, "stop") {
			t.Errorf("message %q does not name stop", fe.Message)
		}
	}
}

func TestDecodeRequestToolContentNull(t *testing.T) {
	// Some clients send content:null on a tool message; the gateway rejects
	// it rather than inventing an empty result.
	fe := checkInvalidRequest(t, `{"model":"m","messages":[{"role":"tool","tool_call_id":"c","content":null}]}`, "messages[0].content")
	if !strings.Contains(fe.Message, "tool") {
		t.Errorf("message %q does not name role tool", fe.Message)
	}
}

// TestDecodeNonUTF8TextFile: a text file that is not UTF-8 (Latin-1, UTF-16)
// cannot be sent back as a string without replacing bytes, so it stays the
// part it came as.
func TestDecodeNonUTF8TextFile(t *testing.T) {
	for name, data := range map[string]string{"latin-1": "caf\xe9", "utf-16": "\xff\xfeh\x00i\x00"} {
		uri := "data:text/plain;base64," + base64.StdEncoding.EncodeToString([]byte(data))
		body := `{"model":"m","messages":[{"role":"user","content":[{"type":"file","file":{"filename":"a.txt","file_data":"` + uri + `"}}]}]}`
		r, err := decodeReq([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if p := r.Messages[0].Parts[0]; p.Kind != fantasy.PartProvider {
			t.Fatalf("%s: decoded %+v, want a provider part", name, p)
		}
		out, err := NewRequest(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := encodeString(t, out); !strings.Contains(got, uri) || strings.Contains(got, "\uFFFD") {
			t.Errorf("%s: bytes not kept: %s", name, got)
		}
	}
}

// TestSendableFile: the decoder's media type test agrees with filePart, which
// sends what it accepts.
func TestSendableFile(t *testing.T) {
	for _, mt := range []string{"image/png", "audio/wav", "audio/x-wav", "audio/mpeg", "audio/mp3", "audio/ogg", "application/pdf", "application/zip", "text/plain", "video/mp4"} {
		for _, name := range []string{"", "a.bin"} {
			f := &fantasy.File{Name: name, MediaType: mt, Data: []byte("hi")}
			_, err := filePart(f)
			if got := sendable(f); got != (err == nil) {
				t.Errorf("%s %q: sendable %v, filePart error %v", mt, name, got, err)
			}
		}
	}
}
