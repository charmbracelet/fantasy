package messages

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
)

// checkInvalid reports the *fantasy.Error DecodeRequest must return for body.
func checkInvalid(t *testing.T, body, param string) *fantasy.Error {
	t.Helper()
	req, err := DecodeRequest([]byte(body))
	if err == nil {
		t.Fatalf("accepted %s:\nrequest %+v", body, req)
	}
	fe, ok := err.(*fantasy.Error)
	if !ok || fe.Kind != fantasy.ErrInvalidRequest || !strings.Contains(fe.Param, param) {
		t.Fatalf("%s: got %+v, want ErrInvalidRequest naming %q", body, err, param)
	}
	return fe
}

// encodeRequest is the wire body NewRequest makes from req.
func encodeRequest(t *testing.T, req *fantasy.Request) []byte {
	t.Helper()
	wire, err := NewRequest(req, nil)
	if err != nil {
		t.Fatalf("accepted request does not re-encode: %v\nrequest %+v", err, req)
	}
	b, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDecodeRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string // the request, re-encoded
	}{
		{"text", `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"system":"s"}`,
			`{"model":"m","max_tokens":10,"system":[{"type":"text","text":"s"}],"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`},
		{"system blocks with cache_control", `{"model":"m","max_tokens":1,"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"hi"}]}`,
			`{"model":"m","max_tokens":1,"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`},
		{"samplers", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}],"temperature":0.2,"top_p":0.9,"top_k":3,"stop_sequences":["a"],"stream":true,"temperature":0.5}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"temperature":0.5,"top_p":0.9,"top_k":3,"stop_sequences":["a"],"stream":true}`},
		{"image base64", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YQ=="}},{"type":"document","title":"t","source":{"type":"base64","media_type":"application/pdf","data":"YQ=="}},{"type":"document","source":{"type":"text","media_type":"text/plain","data":"a"}}]}]}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YQ=="}},{"type":"document","title":"t","source":{"type":"base64","media_type":"application/pdf","data":"YQ=="}},{"type":"document","source":{"type":"text","media_type":"text/plain","data":"a"}}]}]}`},
		// A fetched file has no media type on the wire; see DecodeRequest.
		{"url image and document", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x/a.png"}},{"type":"document","title":"d","source":{"type":"url","url":"https://x/a.pdf"}}]}]}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x/a.png"}},{"type":"document","title":"d","source":{"type":"url","url":"https://x/a.pdf"}}]}]}`},
		{"tool results", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"text","text":"done"},{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"YQ=="}}],"is_error":true,"cache_control":{"type":"ephemeral"}}]}]}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"text","text":"done"},{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"YQ=="}}],"is_error":true,"cache_control":{"type":"ephemeral"}}]}]}`},
		{"assistant history", `{"model":"m","max_tokens":1,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"c2ln"},{"type":"redacted_thinking","data":"ZGF0YQ=="},{"type":"tool_use","id":"a","name":"f","input":{"x":1}},{"type":"server_tool_use","id":"b","name":"web_search","input":{},"caller":{"type":"direct"}}]}]}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"c2ln"},{"type":"redacted_thinking","data":"ZGF0YQ=="},{"type":"tool_use","id":"a","name":"f","input":{"x":1}},{"type":"server_tool_use","id":"b","name":"web_search","input":{},"caller":{"type":"direct"}}]}]}`},
		{"tools and choice", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","description":"d","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral","ttl":"5m"}},{"type":"custom","name":"g","input_schema":{},"allowed_callers":"direct"}],"tool_choice":{"type":"tool","name":"g"}}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"tools":[{"name":"f","description":"d","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral","ttl":"5m"}},{"type":"custom","name":"g","input_schema":{},"allowed_callers":"direct"}],"tool_choice":{"type":"tool","name":"g"}}`},
		{"parallel disabled", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"any","disable_parallel_tool_use":true}}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"tool_choice":{"type":"any","disable_parallel_tool_use":true}}`},
		{"server tool", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":1}],"tool_choice":{"type":"auto"}}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":1}],"tool_choice":{"type":"auto"}}`},
		{"thinking", `{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"enabled","budget_tokens":1000,"display":"summarized"}}`,
			`{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"enabled","budget_tokens":1000,"display":"summarized"}}`},
		{"adaptive thinking and effort", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"low","format":{"type":"json_schema","schema":{"type":"object"}}}}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"adaptive"},"output_config":{"effort":"low","format":{"type":"json_schema","schema":{"type":"object"}}}}`},
		{"disabled thinking", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled"}}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"disabled"}}`},
		{"metadata user", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"u"}}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"metadata":{"user_id":"u"}}`},
		{"unknown members", `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"u","team":"x"},"output_config":{"effort":"high"},"x":[1],"stream":false}`,
			`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"metadata":{"user_id":"u","team":"x"},"output_config":{"effort":"high"},"x":[1],"stream":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := DecodeRequest([]byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if diff := cassette.BodyDiff(encodeRequest(t, req), []byte(tc.want)); len(diff) > 0 {
				t.Errorf("re-encoded body differs: %v\n%s\nwant\n%s", diff, encodeRequest(t, req), tc.want)
			}
			if _, ok := fantasy.OptionFor[*Options](req); !ok {
				t.Fatal("no *Options on the request")
			}
		})
	}
	req, err := DecodeRequest([]byte(`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"any","disable_parallel_tool_use":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := fantasy.OptionFor[*Options](req); o.ParallelToolCalls == nil || *o.ParallelToolCalls {
		t.Errorf("disable_parallel_tool_use did not reach Options: %+v", o)
	}
}

func TestDecodeRequestFields(t *testing.T) {
	body := `{"model":"claude-x","max_tokens":7,"system":"s","messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x/a.png"}},{"type":"document","title":"t","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},{"type":"tool_result","tool_use_id":"c","content":"done","is_error":true}]}],"temperature":0.5,"top_p":0.25,"top_k":9,"stop_sequences":["x"],"unknown":1}`
	req, err := DecodeRequest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if req.Model != "claude-x" || req.MaxTokens != 7 || *req.Temperature != 0.5 || *req.TopP != 0.25 || *req.TopK != 9 || len(req.Stop) != 1 || string(req.Extra["unknown"]) != "1" {
		t.Errorf("scalars wrong: %+v", req)
	}
	if len(req.System) != 1 || req.System[0].Text != "s" {
		t.Errorf("system: %+v", req.System)
	}
	parts := req.Messages[0].Parts
	if len(parts) != 3 {
		t.Fatalf("parts: %+v", parts)
	}
	// A fetched image is an image of unknown subtype: the wire has no media
	// type, and fantasy.File needs one to say which block to send back.
	if f := parts[0].File; parts[0].Kind != fantasy.PartFile || f == nil || f.MediaType != "image/*" || f.URL != "https://x/a.png" {
		t.Errorf("url image: %+v", parts[0])
	}
	if f := parts[1].File; f == nil || f.MediaType != "text/plain" || string(f.Data) != "a\nb" || f.Name != "t" {
		t.Errorf("text document: %+v", parts[1])
	}
	res := parts[2].ToolResult
	if res == nil || res.CallID != "c" || !res.IsError || len(res.Parts) != 1 || res.Parts[0].Text != "done" {
		t.Errorf("tool result: %+v", parts[2])
	}
	req, err = DecodeRequest([]byte(`{"model":"m","max_tokens":1,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"c2ln"},{"type":"redacted_thinking","data":"ZGF0YQ=="},{"type":"server_tool_use","id":"b","name":"w","input":{}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	p := req.Messages[0].Parts
	if r := p[0].Reasoning; p[0].Kind != fantasy.PartReasoning || r.Text != "t" || string(r.Signature) != "c2ln" || r.Producer != fantasy.ProducerOf(API, "m") {
		t.Errorf("thinking: %+v", p[0])
	}
	if r := p[1].Reasoning; string(r.Encrypted) != "ZGF0YQ==" || r.Text != "" {
		t.Errorf("redacted thinking: %+v", p[1])
	}
	if pv := p[2].Provider; pv == nil || pv.Type != "server_tool_use" || pv.Producer != fantasy.ProducerOf(API, "m") || string(pv.Data) != `{"type":"server_tool_use","id":"b","name":"w","input":{}}` {
		t.Errorf("provider block: %+v", p[2])
	}
	if _, err := NewRequest(req, nil); err != nil {
		t.Errorf("history does not re-encode: %v", err)
	}
}

func TestDecodeRequestRejects(t *testing.T) {
	const head = `,"messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct{ body, param string }{
		{`{"model":"m"` + head, "max_tokens"},
		{`{"model":"m","max_tokens":0` + head, "max_tokens"},
		{`{"model":"m","max_tokens":-1` + head, "max_tokens"},
		{`{"model":"m","max_tokens":1.5` + head, "max_tokens"},
		{`{"model":"","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, "model"},
		// fantasy marks replayed blocks "api:model" and reads "#" as a tag.
		{`{"model":"m#1","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, "model"},
		{`{"model":"m","max_tokens":5,"messages":[]}`, "messages"},
		{`{"model":"m","max_tokens":5}`, "messages"},
		{`{"model":"m","max_tokens":5,"messages":"hi"}`, "messages"},
		{`{"model":"m","max_tokens":5,"messages":[null]}`, "messages[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"tool","content":"hi"}]}`, "messages[0].role"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":null}]}`, "messages[0].content"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":""}]}`, "messages[0].content"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[]}]}`, "messages[0].content"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[null]}]}`, "messages[0].content[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":""}]}]}`, "messages[0].content"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi","name":"x"}]}`, "messages[0].name"},
		// tool_result belongs in user messages; tool_use and thinking in
		// assistant ones.
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"tool_result","tool_use_id":"c","content":"x"}]}]}`, "messages[0].content[0].type"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"tool_use","id":"c","name":"f","input":{}}]}]}`, "messages[0].content[0].type"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"thinking","thinking":"t","signature":"s"}]}]}`, "messages[0].content[0].type"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"image","source":{"type":"url","url":"https://x/a.png"}}]}]}`, "messages[0].content[0].type"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"tool_result","content":"x"}]}]}`, "messages[0].content[0].tool_use_id"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"tool_use","name":"f","input":{}}]}]}`, "messages[0].content[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","input":{}}]}]}`, "messages[0].content[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":"x"}]}]}`, "messages[0].content[0].input"},
		// A tool_use block has no Extra in fantasy: an unknown member would
		// be dropped on the way back, so the request is refused.
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{},"caller":{"type":"direct"}}]}]}`, "messages[0].content[0].caller"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":"a","foo":1}]}]}`, "messages[0].content[0].foo"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"t"}]}]}`, "messages[0].content[0].signature"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":""}]}]}`, "messages[0].content[0].signature"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"redacted_thinking"}]}]}`, "messages[0].content[0].data"},
		// The client converter replays provider blocks only from assistant
		// messages: one inside a tool_result would be dropped on the way back.
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"s","name":"web_search","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"s","content":[{"type":"web_search_tool_result","tool_use_id":"s","content":[{"type":"web_search_result","title":"t","url":"https://x","encrypted_content":"e","page_age":null}]}]}]}]}]}`, "messages[1].content[0].content[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"web_search_tool_result","tool_use_id":"s","content":[]}]}]}`, "messages[0].content[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image"}]}]}`, "messages[0].content[0].source"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"not base64"}}]}]}`, "messages[0].content[0].source.data"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"YQ=="}}]}]}`, "messages[0].content[0].source"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YQ==","foo":1}}]}]}`, "messages[0].content[0].source.foo"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"file","file_id":"f"}}]}]}`, "messages[0].content[0].source"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"document","title":"t","context":"c","content":[{"type":"text","text":"a"}]}]}]}`, "messages[0].content[0].context"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"document","content":[{"type":"text","text":"a","citations":[]}]}]}]}`, "messages[0].content[0].content[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"block"}}]}]}`, "messages[0].content[0].cache_control.type"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral","ttl":"10m"}}]}]}`, "messages[0].content[0].cache_control.ttl"},
		// A member of another block type would be dropped on the way back.
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":"a","is_error":true}]}]}`, "messages[0].content[0].is_error"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":"a","content":[{"type":"text","text":"b"}]}]}]}`, "messages[0].content[0].content"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":"a","source":{"type":"url","url":"https://x"}}]}]}`, "messages[0].content[0].source"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{},"title":"t"}]}]}`, "messages[0].content[0].title"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{},"is_error":true}]}]}`, "messages[0].content[0].is_error"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","title":"t","source":{"type":"url","url":"https://x/a.png"}}]}]}`, "messages[0].content[0].title"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"s","id":"i"}]}]}`, "messages[0].content[0].id"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"d","signature":"s"}]}]}`, "messages[0].content[0].signature"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"x","id":"i"}]}]}`, "messages[0].content[0].id"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"a"},"content":[{"type":"text","text":"b"}]}]}]}`, "messages[0].content[0].content"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"document","content":[{"type":"text","text":"a","is_error":true}]}]}]}`, "messages[0].content[0].content[0]"},
		// The API rejects a sampler other than its default with thinking on.
		{`{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"enabled","budget_tokens":1000},"temperature":0.7}`, "temperature"},
		{`{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"adaptive"},"top_p":0.5}`, "top_p"},
		{`{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"enabled","budget_tokens":1000},"top_k":5}`, "top_k"},
		{`{"model":"m","max_tokens":5,"system":[{"type":"image","source":{"type":"url","url":"https://x/a.png"}}],"messages":[{"role":"user","content":"hi"}]}`, "system[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tools":[null]}`, "tools[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tools":[{"description":"d"}]}`, "tools[0].name"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f"}]}`, "tools[0].input_schema"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":{}},"tool_choice":{"type":"auto"}}`, ""},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tools":{"name":"f"}}`, "tools"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"tool"}}`, "tool_choice.name"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"web_search_20250305","name":"web_search"}}`, "tool_choice.type"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"auto","foo":1}}`, "tool_choice.foo"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tool_choice":"auto"}`, "tool_choice"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled"}}`, "thinking.budget_tokens"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive","budget_tokens":10}}`, "thinking.budget_tokens"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"fast"}}`, "thinking.type"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled","budget_tokens":10}}`, "thinking"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":1000}}`, "max_tokens"},
		// The API answers 400 to a forced tool with thinking on.
		{`{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"enabled","budget_tokens":1000},"tool_choice":{"type":"any"}}`, "tool_choice"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"temperature":"hot"}}`, "temperature"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"top_k":1.5}}`, "top_k"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"stop_sequences":"x"}`, "stop_sequences"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"stop_sequences":[1]}`, "stop_sequences[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"stop_sequences":[""]}`, "stop_sequences[0]"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"x":`, ""},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]} x`, ""},
		{``, ""}, {`[]`, ""}, {`null`, ""},
	} {
		t.Run(fmt.Sprintf("%s %s", tc.param, tc.body[min(40, len(tc.body)):min(90, len(tc.body))]), func(t *testing.T) {
			checkInvalid(t, tc.body, tc.param)
		})
	}
	for _, body := range []string{
		`{"model":"m","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{},"cache_control":{"type":"ephemeral"}}]}]}`,
		`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tool_choice":null}`,
		`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"auto"}}`,
		`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"temperature":null}`,
	} {
		if _, err := DecodeRequest([]byte(body)); err != nil {
			t.Errorf("%s rejected: %v", body, err)
		}
	}
}

// Pinned losses in DecodeRequest → NewRequest. Each explains why the
// re-encoded body differs from what the client sent, without changing what
// the model is asked. Adding a difference, or making one disappear without
// fixing its cause, fails TestServerRequestCassettes.
//
// Two more normalizations do not show as a difference, because the decoded
// request re-encodes to itself; a gateway that reads fantasy.Request sees
// them: an image or document fetched by url has no media type on the wire
// and decodes to a file of type image/* or application/pdf, which encodes
// back to the same url source; a document holding plain text content blocks
// decodes to one text/plain file, which the client sends back as a text
// source (the older content shape is not written).
//
// A base64 source's media type decides the block on the way back, not the
// block's own type, since fantasy.File has only the media type: an image
// block carrying application/pdf or text/plain is sent as a document, and a
// document carrying image/png as an image. The request is legal either way
// and means the same to the model. Likewise temperature or top_p of 1 with
// thinking on is the API default and is left out by the client encoder,
// which drops samplers with thinking.
var serverRequestLosses = map[string]string{
	"disable_parallel_tool_use": "tool_choice.disable_parallel_tool_use false is the API default and has no carrier: Options.ParallelToolCalls nil and true both leave it unset",
}

func serverRequestLoss(diff string) string {
	for pattern, why := range serverRequestLosses {
		if strings.Contains(diff, pattern) {
			return why
		}
	}
	return ""
}

func TestServerRequestCassettes(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "*", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	more, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "v2", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var total int
	losses := map[string]int{}
	var unknown []string
	for _, file := range append(files, more...) {
		interactions, err := cassette.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		for i := range interactions {
			in := &interactions[i]
			if !strings.HasSuffix(in.Request.URL, DefaultPath) {
				continue
			}
			total++
			name := fmt.Sprintf("%s interaction %d", file, i)
			req, err := DecodeRequest([]byte(in.Request.Body))
			if err != nil {
				t.Errorf("%s: DecodeRequest: %v", name, err)
				continue
			}
			for _, diff := range cassette.BodyDiff(encodeRequest(t, req), []byte(in.Request.Body)) {
				if why := serverRequestLoss(diff); why != "" {
					losses[why]++
				} else {
					unknown = append(unknown, name+": "+diff)
				}
			}
		}
	}
	if total != 94 {
		t.Fatalf("got %d Messages requests, want 94", total)
	}
	slices.Sort(unknown)
	for _, diff := range unknown {
		t.Errorf("unpinned request difference: %s", diff)
	}
	if want := (map[string]int{serverRequestLosses["disable_parallel_tool_use"]: 28}); !maps.Equal(losses, want) {
		t.Errorf("pinned losses changed:\n got %v\nwant %v", losses, want)
	}
	t.Logf("decoded and re-encoded %d recorded requests; %d pinned losses", total, len(losses))
}

// FuzzDecodeRequest: no input panics, and whatever is accepted re-encodes
// to valid JSON that decodes again to the same body.
func FuzzDecodeRequest(f *testing.F) {
	for _, seed := range []string{
		`{"model":"m","max_tokens":10,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
		`{"model":"m","max_tokens":10,"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"c2ln"},{"type":"tool_use","id":"a","name":"f","input":{"x":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":[{"type":"text","text":"ok"}],"is_error":true}]}],"tools":[{"name":"f","input_schema":{"type":"object"},"x":1}],"tool_choice":{"type":"tool","name":"f"},"thinking":{"type":"enabled","budget_tokens":1000},"output_config":{"effort":"high"},"metadata":{"user_id":"u"},"stream":true}`,
		`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x/a.png"}},{"type":"document","title":"t","content":[{"type":"text","text":"a"}]}]}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`,
		`{"model":"m","max_tokens":1,"messages":[{"role":"assistant","content":[{"type":"web_search_tool_result","tool_use_id":"s","content":[{"type":"web_search_result","url":"https://x","title":"t","encrypted_content":"e","page_age":null}]}]}]}`,
		// Found by fuzzing: a document of empty text blocks is an empty file.
		`{"model":"0","max_tokens":1,"messages":[{"role":"user","content":[{"type":"document","content":[{"type":"text"}]}]}]}`,
		`{`, `null`, `[]`, `{"model":"0","0":{"":{"":"","":{}}}}`, `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"0"}]}],"x":[1,{}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if !jsontext.Value(body).IsValid() {
			return // duplicate names: the input is not strict JSON
		}
		req, err := DecodeRequest(body)
		if err != nil {
			if _, ok := err.(*fantasy.Error); !ok {
				t.Fatalf("error is not a *fantasy.Error: %v", err)
			}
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
		if twice := encodeRequest(t, again); string(twice) != string(once) {
			t.Fatalf("not a fixed point\ninput %q\nonce  %q\ntwice %q", body, once, twice)
		}
	})
}

// TestDecodeRequestKeepsUnknownMembers: every member of metadata and
// output_config is read, whatever its type, so a legal request with one
// this package does not model is not refused. The member stays whole in
// Extra and the request re-encodes unchanged.
func TestDecodeRequestKeepsUnknownMembers(t *testing.T) {
	// base ends inside the request object; each member is added and closed.
	base := `{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`
	for _, member := range []string{
		`,"metadata":{"user_id":"u","team":{"x":1}}`,
		`,"metadata":{"user_id":"u","team":"x","n":1}`,
		`,"metadata":{"team":"user_id","user_id":"u"}`,
		`,"metadata":{"user_id":"u","extra":null}`,
		`,"output_config":{"effort":"high","x":1}`,
		`,"thinking":{"type":"adaptive"},"output_config":{"effort":"high","x":{"a":1}}`,
		`,"thinking":{"type":"adaptive"},"output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object"}},"x":true}`,
		`,"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}`,
	} {
		body := base + member + `}`
		t.Run(member, func(t *testing.T) {
			req, err := DecodeRequest([]byte(body))
			if err != nil {
				t.Fatalf("rejected: %v", err)
			}
			if diff := cassette.BodyDiff(encodeRequest(t, req), []byte(body)); len(diff) > 0 {
				t.Errorf("re-encoded body differs: %v\n%s", diff, encodeRequest(t, req))
			}
		})
	}
}

// TestDecodeRequestNullIsAbsent: a JSON null is an absent member for every
// optional member, as for temperature; the request re-encodes as if the
// member were not there.
func TestDecodeRequestNullIsAbsent(t *testing.T) {
	base := `{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`
	for _, tc := range []struct{ null, plain string }{
		{`,"stop_sequences":null`, ``},
		{`,"tools":null`, ``},
		{`,"thinking":null`, ``},
		{`,"output_config":null`, ``},
		{`,"metadata":null`, ``},
		{`,"tool_choice":null`, ``},
		{`,"system":null`, ``},
		{`,"tools":[{"name":"f","input_schema":{},"description":null}]`, `,"tools":[{"name":"f","input_schema":{}}],"tool_choice":{"type":"auto"}`},
		{`,"tools":[{"name":"f","input_schema":{},"cache_control":null}]`, `,"tools":[{"name":"f","input_schema":{}}],"tool_choice":{"type":"auto"}`},
		{`,"system":[{"type":"text","text":"a","cache_control":null}]`, `,"system":[{"type":"text","text":"a"}]`},
		{`,"system":[{"type":"text","text":"a","cache_control":{"type":"ephemeral","ttl":null}}]`, `,"system":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}]`},
	} {
		t.Run(tc.null, func(t *testing.T) {
			req, err := DecodeRequest([]byte(base + tc.null + `}`))
			if err != nil {
				t.Fatalf("null member rejected: %v", err)
			}
			if diff := cassette.BodyDiff(encodeRequest(t, req), []byte(base+tc.plain+`}`)); len(diff) > 0 {
				t.Errorf("%s re-encodes differently: %v", tc.null, diff)
			}
		})
	}
	// After a set member, a null one is the last value: unset.
	for _, body := range []string{
		base + `,"stop_sequences":["a"],"stop_sequences":null}`,
		base + `,"tools":[{"name":"f","input_schema":{}}],"tools":null}`,
		base + `,"thinking":{"type":"enabled","budget_tokens":1000},"thinking":null}`,
		base + `,"metadata":{"user_id":"u"},"metadata":null}`,
	} {
		req, err := DecodeRequest([]byte(body))
		if err != nil {
			t.Fatalf("rejected: %v", err)
		}
		if diff := cassette.BodyDiff(encodeRequest(t, req), []byte(base+`}`)); len(diff) > 0 {
			t.Errorf("a null after a set member did not unset it: %v", diff)
		}
	}
}

// TestDecodeRequestLastMemberWins: a member that appears twice keeps its
// last value, as decoding the body again would, whatever the first one set.
func TestDecodeRequestLastMemberWins(t *testing.T) {
	base := `{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`
	for _, tc := range []struct{ body, want string }{
		{base + `,"thinking":{"type":"adaptive"},"thinking":{"type":"enabled","budget_tokens":1000}}`, base + `,"thinking":{"type":"enabled","budget_tokens":1000}}`},
		{base + `,"thinking":{"type":"enabled","budget_tokens":1000},"thinking":{"type":"adaptive"}}`, base + `,"thinking":{"type":"adaptive"}}`},
		{base + `,"thinking":{"type":"enabled","budget_tokens":1000,"display":"summarized"},"thinking":{"type":"disabled"}}`, base + `,"thinking":{"type":"disabled"}}`},
		{base + `,"tools":[{"name":"f","input_schema":{}}],"tool_choice":{"type":"auto","disable_parallel_tool_use":true},"tool_choice":{"type":"auto"}}`, base + `,"tools":[{"name":"f","input_schema":{}}],"tool_choice":{"type":"auto"}}`},
		{base + `,"metadata":{"user_id":"u"},"metadata":{"team":"x"}}`, base + `,"metadata":{"team":"x"}}`},
		{base + `,"metadata":{"user_id":"a"},"metadata":{"user_id":"b"}}`, base + `,"metadata":{"user_id":"b"}}`},
		{base + `,"tools":[{"name":"a","input_schema":{}}],"tools":[{"name":"b","input_schema":{}}]}`, base + `,"tools":[{"name":"b","input_schema":{}}],"tool_choice":{"type":"auto"}}`},
	} {
		req, err := DecodeRequest([]byte(tc.body))
		if err != nil {
			t.Fatalf("rejected: %v\n%s", err, tc.body)
		}
		if diff := cassette.BodyDiff(encodeRequest(t, req), []byte(tc.want)); len(diff) > 0 {
			t.Errorf("last value did not win: %v\n%s", diff, tc.body)
		}
	}
}

// TestDecodeRequestSamplersWithThinking: the API default passes, any other
// sampler is refused by name, with either kind of thinking.
func TestDecodeRequestSamplersWithThinking(t *testing.T) {
	base := `{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`
	for _, thinking := range []string{`,"thinking":{"type":"enabled","budget_tokens":1000}`, `,"thinking":{"type":"adaptive"}`} {
		for _, ok := range []string{`,"temperature":1`, `,"top_p":1`, `,"temperature":1,"top_p":1`} {
			req, err := DecodeRequest([]byte(base + thinking + ok + `}`))
			if err != nil {
				t.Fatalf("default sampler %s with thinking rejected: %v", ok, err)
			}
			// The default is left out with thinking on (see serverRequestLosses).
			if diff := cassette.BodyDiff(encodeRequest(t, req), []byte(base+thinking+`}`)); len(diff) > 0 {
				t.Errorf("re-encoded body differs: %v", diff)
			}
		}
		// Without thinking a sampler stays.
		req, err := DecodeRequest([]byte(base + `,"temperature":0.2,"top_p":0.9,"top_k":3}`))
		if err != nil {
			t.Fatal(err)
		}
		if diff := cassette.BodyDiff(encodeRequest(t, req), []byte(base+`,"temperature":0.2,"top_p":0.9,"top_k":3}`)); len(diff) > 0 {
			t.Errorf("samplers without thinking were changed: %v", diff)
		}
	}
	// Disabled thinking is no thinking.
	if _, err := DecodeRequest([]byte(base + `,"thinking":{"type":"disabled"},"temperature":0.2}`)); err != nil {
		t.Errorf("sampler with thinking disabled rejected: %v", err)
	}
}

// TestDecodeRequestBlockErrors: a type error inside a content block names
// the block's index, and quotes the block, since the wire decoder's error
// says only what it expected.
func TestDecodeRequestBlockErrors(t *testing.T) {
	for _, tc := range []struct{ body, param, msg string }{
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":1}]}]}`, "messages[0].content[0]", `invalid content block: expected string, got number in {"type":"text","text":1}`},
		{`{"model":"m","max_tokens":5,"system":[{"type":"text","text":"a"},{"type":"text","text":"b","cache_control":{"type":1}}],"messages":[{"role":"user","content":"hi"}]}`, "system[1]", `invalid content block: expected string, got number in {"type":"text","text":"b","cache_control":{"type":1}}`},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_result","tool_use_id":"c","is_error":"yes"}]}]}`, "messages[1].content[0]", `invalid content block: expected boolean, got string`},
		// The wire decoder's error does not name the member: the block is quoted.
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YQ==","url":1}}]}]}`, "messages[0].content[0]", snippetErr(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YQ==","url":1}}`)},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"document","content":[{"type":"text","text":"a","source":null,"text":1}]}]}]}`, "messages[0].content[0]", snippetErr(`{"type":"document","content":[{"type":"text","text":"a","source":null,"text":1}]}`)},
	} {
		fe := checkInvalid(t, tc.body, tc.param)
		if !strings.Contains(fe.Message, tc.msg) {
			t.Errorf("%s: message %q, want it to contain %q", tc.body, fe.Message, tc.msg)
		}
	}
	// A long block is quoted in part.
	long := strings.Repeat("x", 200)
	fe := checkInvalid(t, `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":"`+long+`","title":1}]}]}`, "messages[0].content[0]")
	if !strings.HasSuffix(fe.Message, "…") || strings.Contains(fe.Message, long) {
		t.Errorf("a long block is not cut short: %q", fe.Message)
	}
}

// TestDecodeRequestMediaTypeDecidesBlock: a base64 source's media type, not
// the block's type, decides the block on the way back (see the note by
// serverRequestLosses).
func TestDecodeRequestMediaTypeDecidesBlock(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"type":"image","source":{"type":"base64","media_type":"application/pdf","data":"YQ=="}}`, `{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"YQ=="}}`},
		{`{"type":"image","source":{"type":"base64","media_type":"text/plain","data":"YQ=="}}`, `{"type":"document","source":{"type":"text","media_type":"text/plain","data":"a"}}`},
		{`{"type":"document","source":{"type":"base64","media_type":"image/png","data":"YQ=="}}`, `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YQ=="}}`},
	} {
		body := `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[` + tc.body + `]}]}`
		req, err := DecodeRequest([]byte(body))
		if err != nil {
			t.Fatalf("rejected: %v", err)
		}
		want := `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[` + tc.want + `]}]}`
		if diff := cassette.BodyDiff(encodeRequest(t, req), []byte(want)); len(diff) > 0 {
			t.Errorf("%s re-encodes differently: %v", tc.body, diff)
		}
	}
}

// TestDecodeRequestNestedProviderBlock: a server tool block inside a
// tool_result is legal, and is refused in so many words, since it cannot be
// forwarded: the client converter drops provider blocks there.
func TestDecodeRequestNestedProviderBlock(t *testing.T) {
	fe := checkInvalid(t, `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"web_search_tool_result","tool_use_id":"s","content":[]}]}]}]}`, "messages[0].content[0].content[0]")
	if fe.Param != "messages[0].content[0].content[0]" || fe.Message != "a web_search_tool_result block at messages[0].content[0].content[0] cannot be carried by fantasy and is not forwarded" {
		t.Errorf("got param %q, message %q", fe.Param, fe.Message)
	}
}

// snippetErr is the error of a block whose text member is a number: the
// wire decoder's message, then the first snippetLen bytes of the block.
func snippetErr(block string) string {
	return `invalid content block: expected string, got number in ` + block[:snippetLen] + "…"
}
