package chatcompletions

import (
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
	r, err := DecodeRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "gpt-test" || r.MaxTokens != 123 || r.Stop[0] != "END" {
		t.Fatalf("scalars: %+v", r)
	}
	if len(r.Extra) != 3 || string(r.Extra["unknown"]) != `{"keep":true}` {
		t.Errorf("Extra = %v", r.Extra)
	}
	o, ok := fantasy.OptionFor[*Options](r)
	if !ok || !o.MaxCompletionTokens || o.ParallelToolCalls == nil || *o.ParallelToolCalls || o.StrictTools == nil || !*o.StrictTools {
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
	if len(user.Parts) != 5 || user.Parts[1].File.URL != "https://example.com/a.png" || user.Parts[2].File.MediaType != "image/png" || string(user.Parts[2].File.Data) != "a" {
		t.Fatalf("user parts: %+v", user.Parts)
	}
	for _, i := range []int{3, 4} {
		p := user.Parts[i]
		if p.Kind != fantasy.PartProvider || p.Provider == nil || !p.Provider.From(API, r.Model) || len(p.Provider.Data) == 0 {
			t.Errorf("provider part %d: %+v", i, p)
		}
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

func TestDecodeRequestReasoningDetails(t *testing.T) {
	r, err := DecodeRequest([]byte(`{"model":"m","messages":[{"role":"assistant","reasoning_details":[{"type":"reasoning.text","text":"think","id":"r1"},{"type":"reasoning.encrypted","data":"c2ln","id":"r2"}]}]}`))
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeRequest([]byte(tc.body))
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
	r, err := DecodeRequest([]byte(`{"model":"m","messages":[{"role":"tool","tool_call_id":"ghost","content":"late"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Messages) != 1 || r.Messages[0].Parts[0].ToolResult.CallID != "ghost" {
		t.Fatalf("orphan result: %+v", r.Messages)
	}
}

func TestDecodeRequestDuplicateCallIDs(t *testing.T) {
	r, err := DecodeRequest([]byte(`{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"a","arguments":"{}"}},{"id":"c","type":"function","function":{"name":"b","arguments":"{}"}}]}]}`))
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
	r, err := DecodeRequest(body)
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
	r, err := DecodeRequest([]byte(`{"model":"m","messages":[],"tools":[{"type":"web_search"}],"x":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Extra["tools"]) != `[{"type":"web_search"}]` {
		t.Fatalf("tools passthrough: %s", r.Extra["tools"])
	}
}
