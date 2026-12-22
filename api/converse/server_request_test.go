package converse

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
)

const (
	claude   = "us.anthropic.claude-haiku-4-5-20251001-v1:0"
	mistral  = "mistral.ministral-3-8b-instruct"
	nova2    = "us.amazon.nova-2-lite-v1:0"
	gptOSS   = "openai.gpt-oss-20b-1:0"
	baseBody = `{"messages":[{"role":"user","content":[{"text":"hi"}]}]`
)

// decode is body decoded for model.
func decode(t *testing.T, model, body string) *fantasy.Request {
	t.Helper()
	req, err := DecodeRequestFor(model, []byte(body))
	if err != nil {
		t.Fatalf("DecodeRequestFor(%s) rejected: %v\n%s", model, err, body)
	}
	return req
}

// checkInvalid fails unless DecodeRequestFor rejects body with
// ErrInvalidRequest naming param.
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

func checkInvalidFor(t *testing.T, model, body, param string) *fantasy.Error {
	t.Helper()
	req, err := DecodeRequestFor(model, []byte(body))
	if err == nil {
		t.Fatalf("accepted %s:\nrequest %+v", body, req)
	}
	fe, ok := err.(*fantasy.Error)
	if !ok || fe.Kind != fantasy.ErrInvalidRequest || !strings.Contains(fe.Param, param) {
		t.Fatalf("%s: got %+v, want ErrInvalidRequest naming %q", body, err, param)
	}
	if fe.API != API {
		t.Errorf("error API %q, want %q", fe.API, API)
	}
	return fe
}

// fixedPoint checks the gateway's fixed point for body: what DecodeRequest
// accepts re-encodes to valid strict JSON, which decodes again to a request
// that re-encodes to the same bytes.
func fixedPoint(t *testing.T, model, body string) []byte {
	t.Helper()
	once := encodeWire(t, decode(t, model, body))
	if !jsontext.Value(once).IsValid() {
		t.Fatalf("invalid JSON %q from %s", once, body)
	}
	twice := encodeWire(t, decode(t, model, string(once)))
	if string(once) != string(twice) {
		t.Fatalf("not a fixed point\ninput %s\nonce  %s\ntwice %s", body, once, twice)
	}
	return once
}

// TestDecodeRequest maps every member of a Converse request.
func TestDecodeRequest(t *testing.T) {
	body := `{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]},{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"think","signature":"c2ln"}}},{"toolUse":{"toolUseId":"t1","name":"f","input":{"a":1}}},{"cachePoint":{"type":"default"}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t1","status":"error","content":[{"text":"boom"},{"image":{"format":"png","source":{"bytes":"YQ=="}}}]}},{"cachePoint":{"type":"default","ttl":"1h"}}]}],"system":[{"text":"be brief"},{"cachePoint":{"type":"default","ttl":"5m"}},{"text":"more"}],"inferenceConfig":{"maxTokens":64,"temperature":0.5,"topP":0.9,"stopSequences":["x"]},"toolConfig":{"tools":[{"toolSpec":{"name":"f","description":"F","inputSchema":{"json":{"type":"object"}},"strict":false}},{"cachePoint":{"type":"default"}}],"toolChoice":{"tool":{"name":"f"}}},"additionalModelRequestFields":{"x":1},"guardrailConfig":{"guardrailIdentifier":"g","id":"g"},"requestMetadata":{"k":"v"},"stream":true}`
	req := decode(t, claude, body)
	if req.Model != claude || req.MaxTokens != 64 || req.Temperature == nil || *req.Temperature != 0.5 || req.TopP == nil || *req.TopP != 0.9 || !slices.Equal(req.Stop, []string{"x"}) {
		t.Errorf("scalar members: %q %d %v %v %v", req.Model, req.MaxTokens, req.Temperature, req.TopP, req.Stop)
	}
	if len(req.System) != 2 || req.System[0].Text != "be brief" || req.System[0].Cache == nil || req.System[0].Cache.TTL != 5*time.Minute || req.System[1].Text != "more" || req.System[1].Cache != nil {
		t.Errorf("system: %+v", req.System)
	}
	m := req.Messages
	if len(m) != 3 || m[0].Role != fantasy.RoleUser || m[1].Role != fantasy.RoleAssistant || m[2].Role != fantasy.RoleUser {
		t.Fatalf("messages: %+v", m)
	}
	parts := m[1].Parts
	r := parts[0].Reasoning
	if len(parts) != 2 || r == nil || r.Text != "think" || string(r.Signature) != "c2ln" || r.Producer != fantasy.ProducerOf(API, claude) {
		t.Errorf("reasoning: %+v", parts[0])
	}
	if c := parts[1].ToolCall; c == nil || c.ID != "t1" || c.Name != "f" || string(c.Input) != `{"a":1}` || parts[1].Cache == nil {
		t.Errorf("tool call: %+v", parts[1])
	}
	res := m[2].Parts[0].ToolResult
	if res == nil || !res.IsError || res.CallID != "t1" || len(res.Parts) != 2 || res.Parts[1].File.MediaType != "image/png" || m[2].Parts[0].Cache.TTL.String() != "1h0m0s" {
		t.Errorf("tool result: %+v", m[2].Parts[0])
	}
	if req.ToolChoice.Mode != fantasy.ToolNamed || req.ToolChoice.Name != "f" || len(req.Tools) != 1 || req.Tools[0].Description != "F" || req.Tools[0].Cache == nil {
		t.Errorf("tools: %+v", req.Tools)
	}
	var strict any
	_ = json.Unmarshal(req.Tools[0].Extra["strict"], &strict)
	if strict != false || len(req.Tools[0].Extra) != 1 {
		t.Errorf("tool extra: %v", req.Tools[0].Extra)
	}
	if rc := req.Reasoning; rc != nil {
		t.Errorf("reasoning config from an unmodeled field: %+v", rc)
	}
	o, _ := fantasy.OptionFor[*Options](req)
	if o == nil || string(o.AdditionalModelRequestFields["x"]) != "1" || len(o.AdditionalModelRequestFields) != 1 {
		t.Errorf("options: %+v", o)
	}
	for _, k := range []string{"guardrailConfig", "requestMetadata", "stream"} {
		if len(req.Extra[k]) == 0 {
			t.Errorf("Extra[%s] missing: %v", k, req.Extra)
		}
	}
	// maxTokens above the budget; a null sampler is an unset one.
	fixedPoint(t, claude, body)
	fixedPoint(t, claude, `{"modelId":"`+claude+`","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":null,"temperature":null,"topP":null,"stopSequences":null},"system":null,"toolConfig":null,"additionalModelRequestFields":null,"guardrailConfig":null,"outputConfig":null}`)
	// Empty text blocks carry nothing, as do an empty inferenceConfig and a
	// null one; a cachePoint marks the block before it, wherever it sits.
	got := fixedPoint(t, claude, `{"modelId":"`+claude+`","messages":[{"role":"user","content":[{"text":""},{"text":"hi"},{"cachePoint":{"type":"default"}},{"text":""}]}],"inferenceConfig":{}}`)
	want := `{"messages":[{"role":"user","content":[{"text":"hi"},{"cachePoint":{"type":"default"}}]}]}`
	equalJSON(t, string(got), want)
}

// TestDecodeRequestFiles: an image or a document maps to a file of its
// format, inline or in S3, and each maps back to its block.
func TestDecodeRequestFiles(t *testing.T) {
	for _, block := range []string{
		`{"image":{"format":"jpeg","source":{"bytes":"YQ=="}}}`,
		`{"image":{"format":"png","source":{"s3Location":{"uri":"s3://b/k.png"}}}}`,
		`{"image":{"format":"gif","source":{"bytes":"YQ==","s3Location":{"uri":"s3://b/k.gif"}}}}`,
		`{"document":{"format":"pdf","name":"report","source":{"bytes":"YQ=="}}}`,
		`{"document":{"name":"my file [2]","format":"txt","source":{"s3Location":{"uri":"s3://b/k.txt"}}}}`,
		`{"document":{"format":"csv","name":"a","source":{"text":"a,b"}}}`,
	} {
		body := `{"modelId":"` + claude + `","messages":[{"role":"user","content":[` + block + `]}]}`
		if strings.Contains(block, `"text":"a,b"`) {
			checkInvalid(t, body, "messages[0].content[0].source.text")
			continue
		}
		got := fixedPoint(t, claude, body)
		equalJSON(t, string(got), `{"messages":[{"role":"user","content":[`+block+`]}]}`)
	}
}

// TestDecodeRequestConsecutiveTurnsMerge: messages of one role in a row
// are one turn to the client, as Converse requires alternation.
func TestDecodeRequestConsecutiveTurnsMerge(t *testing.T) {
	got := fixedPoint(t, claude, `{"modelId":"`+claude+`","messages":[{"role":"user","content":[{"text":"a"}]},{"role":"user","content":[{"text":"b"}]}]}`)
	equalJSON(t, string(got), `{"messages":[{"role":"user","content":[{"text":"a"},{"text":"b"}]}]}`)
}

// TestDecodeRequestLeavesOutDefaults: what carries nothing is not written
// back: toolChoice auto, a successful toolResult's status, empty members.
func TestDecodeRequestLeavesOutDefaults(t *testing.T) {
	body := `{"modelId":"` + claude + `","messages":[{"role":"assistant","content":[{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t","status":"success","content":[{"text":"ok"}]}}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{"type":"object"}},"description":""}}],"toolChoice":{"auto":{}}},"system":[]}`
	got := fixedPoint(t, claude, body)
	want := `{"messages":[{"role":"assistant","content":[{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t","content":[{"text":"ok"}]}}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{"type":"object"}}}}]}}`
	equalJSON(t, string(got), want)
}

// TestDecodeRequestFamilyFields: the members the client derives for a
// model's family become Reasoning and TopK; elsewhere they pass through.
func TestDecodeRequestFamilyFields(t *testing.T) {
	for _, c := range []struct {
		model, fields string
		reasoning     *fantasy.ReasoningConfig
		topK          int
	}{
		{claude, `"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024},"top_k":7}`, &fantasy.ReasoningConfig{Budget: 1024}, 7},
		{claude, `"additionalModelRequestFields":{"thinking":{"type":"disabled"}}`, &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}, 0},
		{nova2, `"additionalModelRequestFields":{"reasoningConfig":{"type":"enabled","maxReasoningEffort":"high"}}`, &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}, 0},
		{nova2, `"additionalModelRequestFields":{"inferenceConfig":{"topK":3}}`, nil, 3},
		{"us.amazon.nova-micro-v1:0", `"additionalModelRequestFields":{"inferenceConfig":{"topK":3}}`, nil, 3},
		{gptOSS, `"additionalModelRequestFields":{"reasoning_effort":"low"}`, &fantasy.ReasoningConfig{Effort: fantasy.EffortLow}, 0},
		{mistral, `"additionalModelRequestFields":{"top_k":5}`, nil, 5},
	} {
		body := `{"modelId":"` + c.model + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":4096},` + c.fields + `}`
		req := decode(t, claude, body)
		if req.Reasoning != c.reasoning && (req.Reasoning == nil || c.reasoning == nil || *req.Reasoning != *c.reasoning) {
			t.Errorf("%s reasoning: got %+v, want %+v", c.model, req.Reasoning, c.reasoning)
		}
		if req.TopK == nil && c.topK != 0 || req.TopK != nil && *req.TopK != c.topK {
			t.Errorf("%s topK: got %v, want %d", c.model, req.TopK, c.topK)
		}
		fixedPoint(t, claude, body)
	}
	// Elsewhere the same members are the caller's own and travel as they are.
	req := decode(t, gptOSS, `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024},"top_k":5}}`)
	if req.Reasoning != nil {
		t.Errorf("gpt-oss decoded Claude thinking: %+v", req.Reasoning)
	}
	o, _ := fantasy.OptionFor[*Options](req)
	if o == nil || len(o.AdditionalModelRequestFields) != 2 || req.TopK != nil {
		t.Errorf("options: %+v", o)
	}
	fixedPoint(t, gptOSS, `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024},"top_k":5}}`)
}

// TestDecodeRequestToolChoiceByFamily: toolResult.status and toolChoice any
// are rejected for a family the client would not send them to.
func TestDecodeRequestToolChoiceByFamily(t *testing.T) {
	tools := `"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{}}}}]`
	result := `{"messages":[{"role":"user","content":[{"text":"hi"}]},{"role":"assistant","content":[{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t","status":"error","content":[{"text":"boom"}]}}]}],` + tools + `}}`
	for _, model := range []string{claude, "us.amazon.nova-micro-v1:0"} {
		fixedPoint(t, model, `{"messages":[{"role":"user","content":[{"text":"hi"}]}],`+tools+`,"toolChoice":{"any":{}}}}`)
		fixedPoint(t, model, result)
	}
	for _, model := range []string{mistral, gptOSS, "meta.llama3-1-70b-instruct-v1:0"} {
		checkInvalidFor(t, model, `{"messages":[{"role":"user","content":[{"text":"hi"}]}],`+tools+`,"toolChoice":{"any":{}}}}`, "toolConfig.toolChoice")
		checkInvalidFor(t, model, result, "messages[2].content[0].toolResult.status")
		// Mistral Large is the one Mistral that takes any.
	}
	fixedPoint(t, "us.mistral.mistral-large-2411-v1:0", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],`+tools+`,"toolChoice":{"any":{}}}}`)
}

// TestDecodeRequestOutputConfig: a JSON schema output is Request.Output;
// anything else stays whole in Extra.
func TestDecodeRequestOutputConfig(t *testing.T) {
	const schema = `{"type":"object"}`
	body := `{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"outputConfig":{"textFormat":{"type":"json_schema","structure":{"jsonSchema":{"schema":"{\"type\":\"object\"}","name":"o"}}}}}`
	req := decode(t, claude, body)
	if req.Output == nil || req.Output.Name != "o" || string(req.Output.Schema) != schema {
		t.Errorf("output: %+v", req.Output)
	}
	fixedPoint(t, claude, body)
	for _, config := range []string{
		`{"textFormat":{"type":"json_schema","structure":{"jsonSchema":{"schema":"{}","description":"d"}}}}`,
		`{"textFormat":{"type":"json","structure":{"jsonSchema":{"schema":"{}"}}}}`,
		`{"textFormat":{"type":"json_schema","structure":{"jsonSchema":{"schema":"{}","name":""}}}}`,
		`{"x":1}`,
	} {
		body := `{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"outputConfig":` + config + `}`
		req := decode(t, claude, body)
		if req.Output != nil || len(req.Extra["outputConfig"]) == 0 {
			t.Errorf("outputConfig %s: output %+v extra %v", config, req.Output, req.Extra)
		}
		fixedPoint(t, claude, body)
	}
}

// cfg is a request with toolConfig.toolConfigMember set to value.
func cfg(toolConfigMember, value string) string {
	return `{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"` + toolConfigMember + `":` + value + `}}`
}

// TestDecodeRequestRejects: a member fantasy cannot carry faithfully is
// rejected with ErrInvalidRequest naming it.
func TestDecodeRequestRejects(t *testing.T) {
	user := `"messages":[{"role":"user","content":[`
	assistant := `"messages":[{"role":"assistant","content":[`
	tools := `"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{}}}]`
	for _, tc := range []struct{ body, param string }{
		{`{"modelId":"","messages":[{"role":"user","content":[{"text":"hi"}]}]}`, "modelId"},
		{`{"modelId":"m#x","messages":[{"role":"user","content":[{"text":"hi"}]}]}`, "modelId"},
		{`{"modelId":"m"}`, "messages"},
		{`{"modelId":"m","messages":{}}`, "messages"},
		{`{"modelId":"m","messages":null}`, "messages"},
		{`{"modelId":"m","messages":[{"role":"system","content":[{"text":"hi"}]}]}`, "messages[0].role"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}],"x":1}]}`, "messages[0].x"},
		{`{"modelId":"m","messages":[{"role":"user","content":[]}]}`, "messages[0].content"},
		{`{"modelId":"m","messages":[{"role":"user","content":null}]}`, "messages[0].content"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":""}]}]}`, "messages[0].content"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"x":1,"x":2}`, "x"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"x":{"a":1,"a":2}}`, "x"},
		// Blocks.
		{`{"modelId":"m",` + user + `{}]}]}`, "messages[0].content[0]"},
		{`{"modelId":"m",` + user + `{"text":"hi","image":{"format":"png","source":{"bytes":"YQ=="}}}]}]}`, "messages[0].content[0]"},
		{`{"modelId":"m",` + user + `{"text":"hi","x":1}]}]}`, "messages[0].content[0].x"},
		{`{"modelId":"m",` + user + `{"text":"hi","text":"there"}]}]}`, "messages[0].content[0].text"},
		{`{"modelId":"m",` + user + `{"video":{"source":{"bytes":"YQ=="}}}]}]}`, "messages[0].content[0].video"},
		{`{"modelId":"m",` + user + `"hi"]}]}`, "messages[0].content[0]"},
		{`{"modelId":"m",` + assistant + `{"image":{"format":"png","source":{"bytes":"YQ=="}}}]}]}`, "messages[0].content[0]"},
		{`{"modelId":"m",` + user + `{"image":{"format":"svg","source":{"bytes":"YQ=="}}}]}]}`, "messages[0].content[0].format"},
		{`{"modelId":"m",` + user + `{"image":{"name":"a","format":"png","source":{}}}]}]}`, "messages[0].content[0].name"},
		{`{"modelId":"m",` + user + `{"image":{"format":"png","source":{"x":1}}}]}]}`, "messages[0].content[0].source.x"},
		{`{"modelId":"m",` + user + `{"image":{"format":"png","source":{"bytes":"!"}}}]}]}`, "messages[0].content[0].source.bytes"},
		{`{"modelId":"m",` + user + `{"image":{"format":"png","source":{"s3Location":{"uri":"s3://b/k","bucketOwner":"o"}}}}]}]}`, "messages[0].content[0].source.s3Location.bucketOwner"},
		{`{"modelId":"m",` + user + `{"image":{"format":"png","source":{"s3Location":{"uri":"https://x/k"}}}}]}]}`, "messages[0].content[0].source.s3Location.uri"},
		{`{"modelId":"m",` + user + `{"document":{"format":"pdf","name":"report","source":{"text":"a"}}}]}]}`, "messages[0].content[0].source.text"},
		{`{"modelId":"m",` + user + `{"document":{"format":"docx","name":"my_doc","source":{"bytes":"YQ=="}}}]}]}`, "messages[0].content[0].name"},
		{`{"modelId":"m",` + user + `{"document":{"format":"docx","name":"a.docx","source":{"bytes":"YQ=="}}}]}]}`, "messages[0].content[0].name"},
		{`{"modelId":"m",` + user + `{"document":{"format":"docx","source":{"bytes":"YQ=="}}}]}]}`, "messages[0].content[0].name"},
		{`{"modelId":"m",` + user + `{"document":{"format":"epub","name":"a","source":{"bytes":"YQ=="}}}]}]}`, "messages[0].content[0].format"},
		// Tool calls and results.
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":[]}}]}]}`, "messages[0].content[0].input"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":null}}]}]}`, "messages[0].content[0].input"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{"a":1,"a":2}}}]}` + `,` + tools + `}}`, "messages[0].content[0].input"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"name":"f","input":{}}}]}` + `,` + tools + `}}`, "messages[0].content[0]"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{},"type":"server_tool_use"}}]}` + `,` + tools + `}}`, "messages[0].content[0].type"},
		{`{"modelId":"m",` + user + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}],` + tools + `}}`, "messages[0].content[0]"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]}]}`, "messages[0].content[0].toolUse"},
		{`{"modelId":"m",` + user + `{"toolResult":{"toolUseId":"t","content":[{"text":"ok"}]}}]}]}`, "messages[0].content[0].toolResult"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t","content":[]}}]}]}`, "messages[1].content[0].toolResult.content"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t","content":[{"text":""}},{"text":""}]}}]}]}`, "messages[1].content[0].toolResult.content"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t","content":[{"json":{"a":1}}]}}]}]}`, "messages[1].content[0].toolResult.content[0].json"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t","content":[{"text":"a","image":{"format":"png","source":{"bytes":"YQ=="}}}]}}]}]}`, "messages[1].content[0].toolResult.content[0]"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t","content":[{"text":"a"}],"status":"failed"}}]}]}`, "messages[1].content[0].toolResult.status"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t","content":[{"text":"a"}],"type":"x"}}]}]}`, "messages[1].content[0].toolResult.type"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"t"}}]}]}`, "messages[1].content[0].toolResult.content"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]},{"role":"assistant","content":[{"toolResult":{"toolUseId":"t","content":[{"text":"a"}]}}]}]}`, "messages[1].content[0]"},
		{`{"modelId":"m",` + assistant + `{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]}`, "messages[0].content[0]"},
		// Reasoning.
		{`{"modelId":"m",` + assistant + `{"reasoningContent":{"reasoningText":{"text":"t"}}}]}`, "messages[0].content[0].reasoningText.signature"},
		{`{"modelId":"m",` + assistant + `{"reasoningContent":{"reasoningText":{"text":"t","signature":""}}}]}`, "messages[0].content[0].reasoningText.signature"},
		{`{"modelId":"m",` + assistant + `{"reasoningContent":{"reasoningText":{"text":"t","signature":"s","x":1}}}]}`, "messages[0].content[0].reasoningText.x"},
		{`{"modelId":"m",` + assistant + `{"reasoningContent":{"reasoningText":{"text":"t","signature":"s"},"redactedContent":"YQ=="}}]}`, "messages[0].content[0]"},
		{`{"modelId":"m",` + assistant + `{"reasoningContent":{"redactedContent":""}}]}`, "messages[0].content[0].redactedContent"},
		{`{"modelId":"m",` + assistant + `{"reasoningContent":{}}]}`, "messages[0].content[0]"},
		{`{"modelId":"m",` + user + `{"reasoningContent":{"redactedContent":"YQ=="}}]}]}`, "messages[0].content[0]"},
		// Cache points.
		{`{"modelId":"m",` + user + `{"cachePoint":{"type":"default"}}]}]}`, "messages[0].content[0]"},
		{`{"modelId":"m",` + user + `{"text":"hi"},{"cachePoint":{"type":"default"}},{"cachePoint":{"type":"default"}}]}]}`, "messages[0].content[2]"},
		{`{"modelId":"m",` + user + `{"text":"hi"},{"cachePoint":{"type":"x"}}]}]}`, "messages[0].content[1].type"},
		{`{"modelId":"m",` + user + `{"text":"hi"},{"cachePoint":{"type":"default","ttl":"10m"}}]}]}`, "messages[0].content[1].ttl"},
		{`{"modelId":"m",` + user + `{"text":"hi"},{"cachePoint":{"type":"default","x":1}}]}]}`, "messages[0].content[1].x"},
		// System.
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"system":[{"guardContent":{"text":"x"}}]}`, "system[0].guardContent"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"system":[{"cachePoint":{"type":"default"}}]}`, "system[0]"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"system":[{"image":{"format":"png","source":{}}}]}`, "system[0]"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"system":"hi"}`, "system"},
		// Inference.
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"topK":1}}`, "inferenceConfig.topK"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":-1}}`, "inferenceConfig.maxTokens"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":"8"}}`, "inferenceConfig.maxTokens"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":1.5}}`, "inferenceConfig.maxTokens"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"temperature":"0"}}`, "inferenceConfig.temperature"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"stopSequences":["a",""]}}`, "inferenceConfig.stopSequences[1]"},
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":[]}`, "inferenceConfig"},
		// Tools.
		{`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"x":1}}`, "toolConfig.x"},
		{cfg("tools", `{}`), "toolConfig.tools"},
		{cfg("tools", `[{"systemTool":{"name":"x"}}]`), "toolConfig.tools[0].systemTool"},
		{cfg("tools", `[{"toolSpec":{"name":"f","inputSchema":{"json":{}}},"cachePoint":{"type":"default"}}]`), "toolConfig.tools[0]"},
		{cfg("tools", `[{"cachePoint":{"type":"default"}}]`), "toolConfig.tools[0]"},
		{cfg("tools", `[{"toolSpec":{"inputSchema":{"json":{}}}}]`), "toolConfig.tools[0].toolSpec.name"},
		{cfg("tools", `[{"toolSpec":{"name":"f"}}]`), "toolConfig.tools[0].toolSpec.inputSchema"},
		{cfg("tools", `[{"toolSpec":{"name":"f","inputSchema":{}}}]`), "toolConfig.tools[0].toolSpec.inputSchema"},
		{cfg("tools", `[{"toolSpec":{"name":"f","inputSchema":{"json":null}}}]`), "toolConfig.tools[0].toolSpec.inputSchema.json"},
		{cfg("tools", `[{"toolSpec":{"name":"f","inputSchema":{"json":{},"x":1}}}]`), "toolConfig.tools[0].toolSpec.inputSchema.x"},
		{cfg("tools", `[{"toolSpec":{"name":"f","inputSchema":{"json":{}},"strict":true,"strict":false}}]`), "toolConfig.tools[0].toolSpec.strict"},
		{cfg("tools", `[{"toolSpec":{"name":"f","inputSchema":{"json":{"type":"object","type":"x"}}}}]`), "toolConfig.tools[0].toolSpec.inputSchema.json"},
		// Tool choice.
		{cfg("toolChoice", `{"tool":{"name":"f"}}`), "toolConfig.toolChoice"},
		{cfg("toolChoice", `{"auto":{},"any":{}}`), "toolConfig.toolChoice"},
		{cfg("toolChoice", `{"auto":{"x":1}}`), "toolConfig.toolChoice.auto"},
		{cfg("toolChoice", `{"x":{}}`), "toolConfig.toolChoice.x"},
		{cfg("toolChoice", `{"tool":{}}`), "toolConfig.toolChoice.tool"},
		{cfg("toolChoice", `{"tool":{"name":"f","name":"g"}}`), "toolConfig.toolChoice.tool.name"},
		{cfg("toolChoice", `{}`), "toolConfig.toolChoice"},
		// Model-specific fields.
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048},"additionalModelRequestFields":{"thinking":{"type":"enabled"},"x":1}}`, "additionalModelRequestFields.thinking.budget_tokens"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024},"x":{"a":1,"a":2}}}`, "additionalModelRequestFields.x"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048},"additionalModelRequestFields":{"thinking":{"type":"adaptive"}}}`, "additionalModelRequestFields.thinking.type"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024,"display":"summarized"}}}`, "additionalModelRequestFields.thinking.display"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048},"additionalModelRequestFields":{"thinking":{"type":"disabled","budget_tokens":1}}}`, "additionalModelRequestFields.thinking.budget_tokens"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":0}}}`, "additionalModelRequestFields.thinking.budget_tokens"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024},"top_k":"5"}}`, "additionalModelRequestFields.top_k"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048,"temperature":1},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024}}}`, "inferenceConfig.temperature"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048,"topP":1},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024}}}`, "inferenceConfig.topP"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":1024},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024}}}`, "inferenceConfig.maxTokens"},
		{`{"modelId":"` + claude + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024}}}`, "inferenceConfig.maxTokens"},
		{`{"modelId":"` + nova2 + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"reasoningConfig":{"type":"enabled","maxReasoningEffort":"xhigh"}}}`, "additionalModelRequestFields.reasoningConfig.maxReasoningEffort"},
		{`{"modelId":"` + nova2 + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"reasoningConfig":{"type":"disabled"}}}`, "additionalModelRequestFields.reasoningConfig.type"},
		{`{"modelId":"` + gptOSS + `","messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"reasoning_effort":"max"}}`, "additionalModelRequestFields.reasoning_effort"},
		{`{"modelId":"us.amazon.nova-micro-v1:0","messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"inferenceConfig":{"topK":1,"x":1}}}`, "additionalModelRequestFields.inferenceConfig.x"},
	} {
		checkInvalid(t, tc.body, tc.param)
	}
	// Claude with thinking on takes no forced tool choice; the converter
	// says so with its own error.
	checkInvalid(t, `{"modelId":"`+claude+`","messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":2048},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":1024}},"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{}}}}],"toolChoice":{"tool":{"name":"f"}}}}`, "tool_choice")
}

// TestDecodeRequestRedactedReasoning: redacted reasoning replays as the
// bytes the model sent, marked for the request's model.
func TestDecodeRequestRedactedReasoning(t *testing.T) {
	body := `{"modelId":"` + claude + `","messages":[{"role":"assistant","content":[{"reasoningContent":{"redactedContent":"YWJj"}}]}]}`
	req := decode(t, claude, body)
	r := req.Messages[0].Parts[0].Reasoning
	if string(r.Encrypted) != "abc" || r.Producer != fantasy.ProducerOf(API, claude) {
		t.Errorf("reasoning %+v", r)
	}
	equalJSON(t, string(fixedPoint(t, claude, body)), `{"messages":[{"role":"assistant","content":[{"reasoningContent":{"redactedContent":"YWJj"}}]}]}`)
}

// equalJSON reports whether two JSON bodies mean the same.
func equalJSON(t *testing.T, got, want string) {
	t.Helper()
	if diff := cassette.BodyDiff([]byte(got), []byte(want)); len(diff) > 0 {
		t.Errorf("body differs: %s\ngot  %s\nwant %s", diff, got, want)
	}
}

// TestDecodeRequestToolExtra: unknown members of a client tool travel in
// ToolSpec.Extra.
func TestDecodeRequestToolExtra(t *testing.T) {
	body := `{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{"type":"object"}},"strict":true}}]}}`
	req := decode(t, claude, body)
	if len(req.Tools) != 1 || len(req.Tools[0].Extra) != 1 {
		t.Fatalf("tools: %+v", req.Tools)
	}
	equalJSON(t, string(fixedPoint(t, claude, body)), `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{"type":"object"}},"strict":true}}]}}`)
	if keys := slices.Sorted(maps.Keys(req.Extra)); len(keys) != 0 {
		t.Errorf("unexpected Extra: %v", req.Extra)
	}
}

// TestNestedPathDepthCap: a malformed value nested past
// nestedMaxDepth is not walked, so a hostile body cannot overflow the
// stack building its path.
func TestNestedPathDepthCap(t *testing.T) {
	if got := nestedPath([]byte(strings.Repeat("[", 100000))); got != "" {
		t.Errorf("deep path %q", got)
	}
	// A shallow malformed value still names where it stops.
	if got := nestedPath([]byte(`{"a":[{"b":1}`)); got != ".a[1]" {
		t.Errorf("shallow path %q", got)
	}
}

// TestDecodeRequestDeepNesting: a malformed message holding nested arrays
// without end is refused with ErrInvalidRequest. Ten million overflowed the
// stack, which kills the process: recover does not catch it.
func TestDecodeRequestDeepNesting(t *testing.T) {
	for _, n := range []int{100_000, 10_000_000} {
		t.Run(strconv.Itoa(n), func(t *testing.T) { deepNesting(t, n) })
	}
}

func deepNesting(t *testing.T, n int) {
	body := `{"modelId":"` + claude + `","messages":[{"role":"user","content":[` + strings.Repeat("[", n) + `]}]}`
	req, err := DecodeRequest([]byte(body))
	if req != nil || err == nil {
		t.Fatalf("deep nesting accepted: %+v %v", req, err)
	}
	fe, ok := err.(*fantasy.Error)
	if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.API != API {
		t.Fatalf("got %v (%T), want %s ErrInvalidRequest", err, err, API)
	}
	if len(fe.Param) > 80 {
		t.Errorf("param names the deep value: %q", fe.Param)
	}
}
