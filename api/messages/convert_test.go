package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

func encodeReq(t *testing.T, r *fantasy.Request) map[string]any {
	t.Helper()
	w, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, release, err := encode(w, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return m
}

func TestSchemaVerbatim(t *testing.T) {
	// v1 dropped required when it was []any and every root key but
	// properties (providers/anthropic/anthropic.go:722-740).
	schema := `{"type":"object","$defs":{"p":{"type":"string"}},"properties":{"a":{"$ref":"#/$defs/p"}},"required":["a"],"additionalProperties":false}`
	m := encodeReq(t, &fantasy.Request{Model: "m", Tools: []fantasy.ToolSpec{{Name: "t", Schema: jsontext.Value(schema)}}})
	got, _ := json.Marshal(m["tools"].([]any)[0].(map[string]any)["input_schema"])
	if !semanticEqual(t, got, []byte(schema)) {
		t.Fatalf("schema = %s", got)
	}
}

func TestNoHTMLEscaping(t *testing.T) {
	w, _ := NewRequest(&fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("a<b && c>d")}}, nil)
	body, release, _ := encode(w, nil)
	defer release()
	if !bytes.Contains(body, []byte("a<b && c>d")) {
		t.Fatalf("escaped: %s", body)
	}
}

func TestMergeAndToolResults(t *testing.T) {
	img := fantasy.FilePart("image/png", []byte{1, 2, 3})
	m := encodeReq(t, &fantasy.Request{Model: "m", Messages: []fantasy.Message{
		fantasy.User("a"),
		fantasy.User("b"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			fantasy.TextPart(""), // dropped: the API rejects empty text
			fantasy.ToolCallPart(fantasy.ToolCall{ID: "1", Name: "x", Input: jsontext.Value(`{"q":`)}),
		}},
		{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{
			CallID: "1", Name: "x", IsError: true, Parts: []fantasy.Part{fantasy.TextPart("boom"), img},
		})}},
		fantasy.User("c"),
	}})
	got, _ := json.Marshal(m["messages"])
	want := `[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"1","name":"x","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","is_error":true,"content":[{"type":"text","text":"boom"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AQID"}}]},{"type":"text","text":"c"}]}]`
	if !semanticEqual(t, got, []byte(want)) {
		t.Fatalf("messages:\n got %s\nwant %s", got, want)
	}
}

func TestReasoningReplay(t *testing.T) {
	reason := func(r fantasy.Reasoning) fantasy.Part {
		return fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &r}
	}
	m := encodeReq(t, &fantasy.Request{Model: "m", Messages: []fantasy.Message{
		fantasy.User("q"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			reason(fantasy.Reasoning{Text: "mine", Signature: []byte("sig"), Producer: "messages:claude-x/app"}),
			reason(fantasy.Reasoning{Encrypted: []byte("enc"), Producer: "messages:claude-x"}),
			reason(fantasy.Reasoning{Text: "unsigned", Producer: "messages:claude-x"}),
			reason(fantasy.Reasoning{Text: "theirs", Signature: []byte("gem"), Producer: "generatecontent:gemini"}),
			reason(fantasy.Reasoning{Text: "", Signature: []byte("omitted"), Producer: "messages:claude-x"}),
			fantasy.TextPart("answer"),
		}},
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			reason(fantasy.Reasoning{Text: "foreign only", Producer: "chatcompletions:x"}),
		}},
	}})
	got, _ := json.Marshal(m["messages"].([]any)[1])
	want := `{"role":"assistant","content":[{"type":"thinking","thinking":"mine","signature":"sig"},{"type":"redacted_thinking","data":"enc"},{"type":"thinking","thinking":"","signature":"omitted"},{"type":"text","text":"answer"}]}`
	if !semanticEqual(t, got, []byte(want)) {
		t.Fatalf("got %s", got)
	}
	if n := len(m["messages"].([]any)); n != 2 {
		t.Fatalf("assistant message with only foreign reasoning was kept: %d messages", n)
	}
	_, err := NewRequest(&fantasy.Request{Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
		reason(fantasy.Reasoning{Signature: []byte{0xff}, Producer: "messages:m"}),
	}}}}, nil)
	if fantasy.KindOf(err) != fantasy.ErrReasoningRejected {
		t.Fatalf("invalid UTF-8 signature: %v", err)
	}
}

func TestThinkingConfig(t *testing.T) {
	cases := []struct {
		name string
		req  fantasy.Request
		want string // thinking, max_tokens, output_config
		err  fantasy.ErrorKind
	}{
		{"none", fantasy.Request{}, `null 4096 null`, 0},
		{"budget", fantasy.Request{MaxTokens: 4096, Reasoning: &fantasy.ReasoningConfig{Budget: 4000}}, `{"budget_tokens":4000,"type":"enabled"} 4096 null`, 0},
		{"budget raises default max", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Budget: 8000}}, `{"budget_tokens":8000,"type":"enabled"} 12096 null`, 0},
		{"budget over max", fantasy.Request{MaxTokens: 2000, Reasoning: &fantasy.ReasoningConfig{Budget: 4000}}, ``, fantasy.ErrInvalidRequest},
		{"effort high", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}}, `{"budget_tokens":16384,"type":"enabled"} 20480 null`, 0},
		{"effort xhigh", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortXHigh}}, `{"budget_tokens":24576,"type":"enabled"} 28672 null`, 0},
		{"effort max", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortMax}}, `{"budget_tokens":32768,"type":"enabled"} 36864 null`, 0},
		{"adaptive xhigh", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortXHigh}, Options: []fantasy.Option{&Options{AdaptiveThinking: true}}},
			`{"type":"adaptive"} 4096 {"effort":"xhigh"}`, 0},
		{"adaptive high", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}, Options: []fantasy.Option{&Options{AdaptiveThinking: true}}},
			`{"type":"adaptive"} 4096 {"effort":"high"}`, 0},
		{"effort fits max", fantasy.Request{MaxTokens: 5000, Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}}, `{"budget_tokens":4999,"type":"enabled"} 5000 null`, 0},
		{"effort none", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}}, `{"type":"disabled"} 4096 null`, 0},
		{"adaptive", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortMax}, Options: []fantasy.Option{&Options{AdaptiveThinking: true, ThinkingDisplay: "summarized"}}},
			`{"display":"summarized","type":"adaptive"} 4096 {"effort":"max"}`, 0},
		{"sampling dropped", fantasy.Request{Temperature: new(0.5), TopP: new(0.9), TopK: new(5), Reasoning: &fantasy.ReasoningConfig{Budget: 1024}},
			`{"budget_tokens":1024,"type":"enabled"} 4096 null`, 0},
		{"output", fantasy.Request{Output: &fantasy.OutputSchema{Name: "o", Schema: jsontext.Value(`{"type":"object"}`)}},
			`null 4096 {"format":{"schema":{"type":"object"},"type":"json_schema"}}`, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.req.Model = "m"
			w, err := NewRequest(&c.req, nil)
			if c.err != 0 || err != nil {
				if fantasy.KindOf(err) != c.err {
					t.Fatalf("err = %v, want kind %v", err, c.err)
				}
				return
			}
			body, release, _ := encode(w, nil)
			defer release()
			var m map[string]jsontext.Value
			json.Unmarshal(body, &m)
			got := strings.Join([]string{canon(m["thinking"]), canon(m["max_tokens"]), canon(m["output_config"])}, " ")
			if c.req.Reasoning != nil && (m["temperature"] != nil || m["top_p"] != nil || m["top_k"] != nil) {
				t.Fatalf("sampling kept with thinking: %s", body)
			}
			if got != c.want {
				t.Fatalf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

func canon(v jsontext.Value) string {
	if v == nil {
		return "null"
	}
	var x any
	json.Unmarshal(v, &x)
	b, _ := json.Marshal(x, json.Deterministic(true))
	return string(b)
}

func TestToolChoiceCacheExtra(t *testing.T) {
	tools := []fantasy.ToolSpec{{Name: "t", Schema: jsontext.Value(`{"type":"object"}`)}}
	for _, c := range []struct {
		choice fantasy.ToolChoice
		want   string
	}{
		{fantasy.ToolChoice{}, `{"disable_parallel_tool_use":true,"type":"auto"}`},
		{fantasy.ToolChoice{Mode: fantasy.ToolNone}, `{"type":"none"}`},
		{fantasy.ToolChoice{Mode: fantasy.ToolRequired}, `{"disable_parallel_tool_use":true,"type":"any"}`},
		{fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "t"}, `{"disable_parallel_tool_use":true,"name":"t","type":"tool"}`},
	} {
		w, _ := NewRequest(&fantasy.Request{Tools: tools, ToolChoice: c.choice, ParallelToolCalls: new(false)}, nil)
		body, release, _ := encode(w, nil)
		var m map[string]jsontext.Value
		json.Unmarshal(body, &m)
		if got := canon(m["tool_choice"]); got != c.want {
			t.Errorf("%+v: got %s want %s", c.choice, got, c.want)
		}
		release()
	}

	sys := fantasy.TextPart("s")
	sys.Cache = &fantasy.CacheHint{TTL: time.Hour}
	u := fantasy.TextPart("u")
	u.Cache = &fantasy.CacheHint{TTL: 5 * time.Minute}
	m := encodeReq(t, &fantasy.Request{
		Model: "m", System: []fantasy.Part{sys}, Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{u}}},
		Options: []fantasy.Option{&Options{Extra: map[string]jsontext.Value{"model": jsontext.Value(`"override"`), "service_tier": jsontext.Value(`"auto"`)}}},
	})
	got, _ := json.Marshal(m, json.Deterministic(true))
	want := `{"max_tokens":4096,"messages":[{"content":[{"cache_control":{"ttl":"5m","type":"ephemeral"},"text":"u","type":"text"}],"role":"user"}],"model":"override","service_tier":"auto","system":[{"cache_control":{"ttl":"1h","type":"ephemeral"},"text":"s","type":"text"}]}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestWireRoundTrip(t *testing.T) {
	// Decoding a request and encoding it again keeps every member,
	// including unmodeled blocks, fields and string shorthands.
	in := `{"model":"m","max_tokens":10,"system":"be brief","messages":[{"role":"user","content":"hi"},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"s"},{"type":"server_tool_use","id":"s1","name":"web_search","input":{"q":"x"}},` +
		`{"type":"web_search_tool_result","tool_use_id":"s1","content":[{"type":"web_search_result","url":"u","encrypted_content":"e"}]},` +
		`{"type":"text","text":"t","citations":[{"type":"x"}]}]}],` +
		`"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":3},{"name":"f","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral","ttl":"1h"}}],` +
		`"thinking":{"type":"enabled","budget_tokens":1024},"metadata":{"user_id":"u"},"anthropic_version":"bedrock-2023-05-31"}`
	var r Request
	if err := json.Unmarshal([]byte(in), &r); err != nil {
		t.Fatal(err)
	}
	out, release, err := encode(&r, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	want := strings.Replace(strings.Replace(in, `"system":"be brief"`, `"system":[{"type":"text","text":"be brief"}]`, 1),
		`"content":"hi"`, `"content":[{"type":"text","text":"hi"}]`, 1)
	if !semanticEqual(t, out, []byte(want)) {
		t.Fatalf("got  %s\nwant %s", out, want)
	}
}

func TestInvalidUTF8ToolOutput(t *testing.T) {
	// Binary tool output must not fail the turn: bad bytes become U+FFFD,
	// as v1's encoding/json did; NUL survives as an escape.
	m := encodeReq(t, &fantasy.Request{Messages: []fantasy.Message{{Role: fantasy.RoleTool, Parts: []fantasy.Part{
		fantasy.ToolResultPart(fantasy.ToolResult{CallID: "1", Parts: []fantasy.Part{fantasy.TextPart("a\xffb\x00c")}}),
	}}}})
	got := m["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
	if got != "a\uFFFDb\x00c" {
		t.Fatalf("%q", got)
	}
}

func TestProviderReplay(t *testing.T) {
	block := jsontext.Value(`{"type":"web_search_tool_result","tool_use_id":"s1","content":[{"type":"web_search_result","url":"u","encrypted_content":"e"}]}`)
	part := func(producer string, cache bool) fantasy.Part {
		p := fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: "web_search_tool_result", Data: block}}
		if cache {
			p.Cache = &fantasy.CacheHint{}
		}
		return p
	}
	cases := []struct {
		name, model string
		part        fantasy.Part
		want        string // replayed block, or "" when dropped
	}{
		{"same model", "claude-x", part("messages:claude-x", false), string(block)},
		{"tagged", "claude-x", part("messages:claude-x#acct2", false), string(block)},
		{"other model", "claude-y", part("messages:claude-x", false), ""},
		{"other api", "claude-x", part("responses:claude-x", false), ""},
		{"cache hint", "claude-x", part("messages:claude-x", true),
			`{"type":"web_search_tool_result","tool_use_id":"s1","content":[{"type":"web_search_result","url":"u","encrypted_content":"e"}],"cache_control":{"type":"ephemeral"}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := encodeReq(t, &fantasy.Request{Model: c.model, Messages: []fantasy.Message{
				fantasy.User("q"),
				{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{c.part, fantasy.TextPart("a")}},
			}})
			content := m["messages"].([]any)[1].(map[string]any)["content"].([]any)
			if c.want == "" {
				if len(content) != 1 {
					t.Fatalf("provider block not dropped: %s", mustJSON(content))
				}
				return
			}
			got, _ := json.Marshal(content[0])
			if len(content) != 2 || !semanticEqual(t, got, []byte(c.want)) {
				t.Fatalf("got %s\nwant %s", mustJSON(content), c.want)
			}
		})
	}
}

func TestToolCacheAndServerTools(t *testing.T) {
	m := encodeReq(t, &fantasy.Request{
		Tools: []fantasy.ToolSpec{
			{Name: "a", Schema: jsontext.Value(`{"type":"object"}`)},
			{Name: "b", Schema: jsontext.Value(`{"type":"object"}`), Cache: &fantasy.CacheHint{TTL: time.Hour}},
		},
		Options: []fantasy.Option{&Options{Tools: []Tool{{Type: "web_search_20250305", Name: "web_search", Extra: map[string]jsontext.Value{"max_uses": jsontext.Value("3")}}}}},
	})
	got, _ := json.Marshal(m["tools"])
	want := `[{"name":"a","input_schema":{"type":"object"}},{"name":"b","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral","ttl":"1h"}},{"type":"web_search_20250305","name":"web_search","max_uses":3}]`
	if !semanticEqual(t, got, []byte(want)) {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestInvalidToolCallReplay(t *testing.T) {
	for _, c := range []fantasy.ToolCall{
		{ID: "1", Name: "x", Input: jsontext.Value(`"{\"q\":"`), Invalid: true},
		{ID: "1", Name: "x", Input: jsontext.Value(`[1]`)}, // not an object
		{ID: "1", Name: "x"},
	} {
		m := encodeReq(t, &fantasy.Request{Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(c)}}}})
		got, _ := json.Marshal(m["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["input"])
		if string(got) != `{}` {
			t.Errorf("%s: input %s", c.Input, got)
		}
	}
}

func TestSetMember(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"a":1,"input":{},"b":2}`, `{"a":1,"input":{"q":1},"b":2}`},
		{`{"a":1}`, `{"a":1,"input":{"q":1}}`},
	} {
		got, err := setMember(jsontext.Value(c.in), "input", jsontext.Value(`{"q":1}`))
		if err != nil || string(got) != c.want {
			t.Errorf("%s: %s %v", c.in, got, err)
		}
	}
	if _, err := setMember(jsontext.Value(`[1]`), "x", jsontext.Value(`1`)); err == nil {
		t.Error("array accepted")
	}
}

func TestEncodeExtras(t *testing.T) {
	// An empty Extra value deletes the member (jsonw); a key naming a
	// modeled member replaces it, at every level that has Extra.
	r := &Request{
		Model: "m", MaxTokens: 5,
		Messages: []Message{{Role: "user", Content: Content{{
			Type: BlockImage, Text: "dropped",
			Source: &Source{Type: "base64", Data: "AA==", Extra: map[string]jsontext.Value{"data": jsontext.Value(`"BB=="`), "e": nil}},
			Extra:  map[string]jsontext.Value{"text": jsontext.Value(`"kept"`), "z": {}},
		}}}},
		Tools: []Tool{{Name: "t", InputSchema: jsontext.Value(`{"type":"object"}`),
			Extra: map[string]jsontext.Value{"input_schema": jsontext.Value(`{"type":"string"}`), "n": nil}}},
		Extra: map[string]jsontext.Value{"max_tokens": jsontext.Value("9"), "empty": nil},
	}
	body, release, err := encode(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	want := `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"BB=="},"text":"kept"}]}],` +
		`"tools":[{"name":"t","input_schema":{"type":"string"}}],"max_tokens":9}`
	if string(body) != want {
		t.Fatalf("got  %s\nwant %s", body, want)
	}
}

func TestEncodeMatchesMarshal(t *testing.T) {
	// Raw values are compacted and their strings canonicalized once, so
	// Encode and json.Marshal agree byte for byte even on spaced input.
	r := &Request{
		Model: "m",
		Messages: []Message{{Role: "assistant", Content: Content{
			{Type: BlockToolUse, ID: "1", Name: "x", Input: jsontext.Value("{ \"q\" : \"\\u0041\\/é\" ,\n \"n\": [1, 2.50, 1e3] }")},
			{Type: "web_search_tool_result", Raw: jsontext.Value(`{ "type" : "web_search_tool_result", "content" : [ ] }`)},
		}}},
		Tools:        []Tool{{Name: "t", InputSchema: jsontext.Value("{\n  \"type\": \"object\",\n  \"properties\": {}\n}")}},
		OutputConfig: &OutputConfig{Format: &OutputFormat{Type: "json_schema", Schema: jsontext.Value(` { "type" : "object" } `)}},
		Extra:        map[string]jsontext.Value{"x": jsontext.Value(" [ \"\\u00e9\" , null ] ")},
	}
	body, release, err := encode(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	marshaled, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != string(marshaled) {
		t.Fatalf("Encode      %s\njson.Marshal %s", body, marshaled)
	}
	want := `{"model":"m","max_tokens":0,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"1","name":"x","input":{"q":"A/é","n":[1,2.50,1e3]}},` +
		`{"type":"web_search_tool_result","content":[]}]}],"tools":[{"name":"t","input_schema":{"type":"object","properties":{}}}],` +
		`"output_config":{"format":{"type":"json_schema","schema":{"type":"object"}}},"x":["é",null]}`
	if string(body) != want {
		t.Fatalf("got  %s\nwant %s", body, want)
	}

	// Encode allows duplicate names in raw values (the API decides);
	// json.Marshal applies its default and rejects them.
	r = &Request{Tools: []Tool{{Name: "t", InputSchema: jsontext.Value(`{"a":1,"a":2}`)}}}
	if body, release, err := encode(r, nil); err != nil || !strings.Contains(string(body), `{"a":1,"a":2}`) {
		t.Fatalf("Encode: %s %v", body, err)
	} else {
		release()
	}
	if _, err := json.Marshal(r); err == nil {
		t.Fatal("json.Marshal accepted duplicate names")
	}
	if _, _, err := encode(&Request{Extra: map[string]jsontext.Value{"x": jsontext.Value(`{`)}}, nil); err == nil {
		t.Fatal("invalid raw accepted")
	}
}

// TestEffortScale pins every fantasy.Effort to its wire level, so a new
// level cannot fall through to the default unnoticed.
func TestEffortScale(t *testing.T) {
	want := map[fantasy.Effort]string{
		fantasy.EffortAuto:    "8192 ",
		fantasy.EffortNone:    "8192 ",
		fantasy.EffortMinimal: "1024 low",
		fantasy.EffortLow:     "2048 low",
		fantasy.EffortMedium:  "8192 medium",
		fantasy.EffortHigh:    "16384 high",
		fantasy.EffortXHigh:   "24576 xhigh",
		fantasy.EffortMax:     "32768 max",
	}
	for e := fantasy.EffortAuto; e <= fantasy.EffortMax; e++ {
		w, ok := want[e]
		if !ok {
			t.Fatalf("effort %d has no expectation", e)
		}
		if got := strconv.Itoa(effortBudget(e)) + " " + effortLevel(e); got != w {
			t.Errorf("effort %d: %v, want %v", e, got, w)
		}
	}
}
