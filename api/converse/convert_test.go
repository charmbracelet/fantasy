package converse

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

func encode(t *testing.T, w *Request) string {
	t.Helper()
	b, release, err := Encode(w)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	return string(b)
}

func convert(t *testing.T, r *fantasy.Request) string {
	t.Helper()
	w, err := NewRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	return encode(t, w)
}

func ptr[T any](v T) *T { return &v }

func TestConvert(t *testing.T) {
	cache := &fantasy.CacheHint{}
	schema := jsontext.Value(`{"type":"object","properties":{"a":{"type":"integer"}}}`)
	for _, tc := range []struct {
		name string
		req  fantasy.Request
		want string
	}{
		{"minimal", fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`},
		{"inference and system cache",
			fantasy.Request{Model: "m", MaxTokens: 10, Temperature: ptr(0.5), TopP: ptr(0.9), Stop: []string{"7"},
				System:   []fantasy.Part{{Kind: fantasy.PartText, Text: "sys <b>&", Cache: cache}},
				Messages: []fantasy.Message{fantasy.User("hi")}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}],"system":[{"text":"sys <b>&"},{"cachePoint":{"type":"default"}}],"inferenceConfig":{"maxTokens":10,"temperature":0.5,"topP":0.9,"stopSequences":["7"]}}`},
		{"tools with cache and required choice",
			fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")},
				Tools:      []fantasy.ToolSpec{{Name: "add", Description: "Add.", Schema: schema, Cache: &fantasy.CacheHint{TTL: time.Hour}}, {Name: "x"}},
				ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolRequired}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"add","description":"Add.","inputSchema":{"json":{"type":"object","properties":{"a":{"type":"integer"}}}}}},{"cachePoint":{"type":"default","ttl":"1h"}},{"toolSpec":{"name":"x","inputSchema":{"json":{"type":"object"}}}}],"toolChoice":{"any":{}}}}`},
		{"named choice", fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")},
			Tools: []fantasy.ToolSpec{{Name: "x", Schema: schema}}, ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "x"}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"x","inputSchema":{"json":{"type":"object","properties":{"a":{"type":"integer"}}}}}}],"toolChoice":{"tool":{"name":"x"}}}}`},
		{"none drops tools", fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")},
			Tools: []fantasy.ToolSpec{{Name: "x"}}, ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolNone}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`},
		{"claude thinking drops sampling", fantasy.Request{Model: "us.anthropic.claude-haiku-4-5", Temperature: ptr(1.0), TopK: ptr(5),
			Reasoning: &fantasy.ReasoningConfig{Budget: 2000}, Messages: []fantasy.Message{fantasy.User("hi")}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":6096},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":2000},"top_k":5}}`},
		{"nova 2 effort and nova top k", fantasy.Request{Model: "us.amazon.nova-2-lite-v1:0", TopK: ptr(3),
			Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}, Messages: []fantasy.Message{fantasy.User("hi")}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"inferenceConfig":{"topK":3},"reasoningConfig":{"type":"enabled","maxReasoningEffort":"high"}}}`},
		{"gpt-oss effort", fantasy.Request{Model: "openai.gpt-oss-20b-1:0", Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortLow}, Messages: []fantasy.Message{fantasy.User("hi")}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"reasoning_effort":"low"}}`},
		{"deepseek reasons unasked", fantasy.Request{Model: "us.deepseek.r1-v1:0", TopK: ptr(3), Reasoning: &fantasy.ReasoningConfig{}, Messages: []fantasy.Message{fantasy.User("hi")}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`},
		{"options and extra", fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")},
			Extra:   map[string]jsontext.Value{"serviceTier": []byte(`{"type":"priority"}`)},
			Options: []fantasy.Option{&Options{AdditionalModelRequestFields: map[string]jsontext.Value{"x": []byte(`1`)}, AdditionalModelResponseFieldPaths: []string{"/stop_sequence"}}}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"x":1},"additionalModelResponseFieldPaths":["/stop_sequence"],"serviceTier":{"type":"priority"}}`},
		{"output schema", fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}, Output: &fantasy.OutputSchema{Name: "p", Schema: []byte(`{"type":"object"}`)}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}],"outputConfig":{"textFormat":{"type":"json_schema","structure":{"jsonSchema":{"schema":"{\"type\":\"object\"}","name":"p"}}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := convert(t, &tc.req); got != tc.want {
				t.Fatalf("\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestConvertHistory(t *testing.T) {
	model := "us.anthropic.claude-haiku-4-5"
	call := fantasy.ToolCall{ID: "t1", Name: "add", Input: jsontext.Value(`{"a":1}`)}
	req := &fantasy.Request{Model: model, Tools: []fantasy.ToolSpec{{Name: "add"}}, ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolNone},
		Messages: []fantasy.Message{
			fantasy.User("one"),
			fantasy.User("two"), // merged with the previous user turn
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
				{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "hm", Signature: []byte("sig"), Producer: producerFor(model)}},
				{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Encrypted: []byte{1, 2, 3}, Producer: producerFor(model)}},
				{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "other", Signature: []byte("x"), Producer: "messages:" + model}},
				{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "unsigned", Producer: producerFor(model)}},
				{Kind: fantasy.PartProvider, Provider: &fantasy.Provider{Producer: producerFor(model), Type: "x", Data: []byte(`{}`)}},
				fantasy.TextPart(""),
				fantasy.ToolCallPart(call),
				fantasy.ToolCallPart(fantasy.ToolCall{ID: "t2", Name: "add", Input: jsontext.Value(`"{\"a\""`), Invalid: true}),
			}},
			{Role: fantasy.RoleTool, Parts: []fantasy.Part{
				fantasy.ToolResultPart(fantasy.ToolResult{CallID: "t1", Parts: []fantasy.Part{fantasy.TextPart("2"), fantasy.FilePart("image/png", []byte{0x89})}}),
				{Kind: fantasy.PartToolResult, ToolResult: &fantasy.ToolResult{CallID: "t2", IsError: true}, Cache: &fantasy.CacheHint{}},
			}},
			{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.FilePart("application/pdf", []byte("%PDF")), {Kind: fantasy.PartFile, File: &fantasy.File{MediaType: "text/plain", Name: "notes v2.txt", Data: []byte("n")}}}},
		}}
	want := `{"messages":[` +
		`{"role":"user","content":[{"text":"one"},{"text":"two"}]},` +
		`{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"hm","signature":"sig"}}},{"reasoningContent":{"redactedContent":"AQID"}},` +
		`{"toolUse":{"toolUseId":"t1","name":"add","input":{"a":1}}},{"toolUse":{"toolUseId":"t2","name":"add","input":{}}}]},` +
		`{"role":"user","content":[{"toolResult":{"toolUseId":"t1","content":[{"text":"2"},{"image":{"format":"png","source":{"bytes":"iQ=="}}}]}},` +
		`{"toolResult":{"toolUseId":"t2","content":[{"text":"(no output)"}],"status":"error"}},{"cachePoint":{"type":"default"}},` +
		`{"document":{"format":"pdf","name":"document-1","source":{"bytes":"JVBERg=="}}},{"document":{"format":"txt","name":"notes v2","source":{"bytes":"bg=="}}}]}],` +
		`"toolConfig":{"tools":[{"toolSpec":{"name":"add","inputSchema":{"json":{"type":"object"}}}}]}}`
	if got := convert(t, req); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

func producerFor(model string) string { return fantasy.ProducerOf(API, model) }

func TestConvertErrors(t *testing.T) {
	for name, req := range map[string]fantasy.Request{
		"system file":       {System: []fantasy.Part{fantasy.FilePart("image/png", nil)}},
		"assistant file":    {Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.FilePart("image/png", nil)}}}},
		"media type":        {Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.FilePart("audio/wav", nil)}}}},
		"http url":          {Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{{Kind: fantasy.PartFile, File: &fantasy.File{MediaType: "image/png", URL: "https://x"}}}}}},
		"named without":     {Tools: []fantasy.ToolSpec{{Name: "x"}}, ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolNamed}},
		"budget over max":   {Model: "anthropic.claude", MaxTokens: 1000, Reasoning: &fantasy.ReasoningConfig{Budget: 2000}},
		"tool result kinds": {Messages: []fantasy.Message{{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{Parts: []fantasy.Part{{Kind: fantasy.PartReasoning}}})}}}},
	} {
		if _, err := NewRequest(&req); fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestS3File(t *testing.T) {
	got := convert(t, &fantasy.Request{Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{{Kind: fantasy.PartFile, File: &fantasy.File{MediaType: "image/jpeg", URL: "s3://b/k.jpg"}}}}}})
	if want := `{"messages":[{"role":"user","content":[{"image":{"format":"jpeg","source":{"s3Location":{"uri":"s3://b/k.jpg"}}}}]}]}`; got != want {
		t.Fatal(got)
	}
}

func TestFamily(t *testing.T) {
	for id, want := range map[string]family{
		"us.anthropic.claude-haiku-4-5-20251001-v1:0":                         familyAnthropic,
		"arn:aws:bedrock:us-east-1:1:inference-profile/us.amazon.nova-2-lite": familyNova2,
		"amazon.nova-micro-v1:0":                                              familyNova,
		"mistral.ministral-3-8b-instruct":                                     familyMistral,
		"openai.gpt-oss-20b-1:0":                                              familyGPTOSS,
		"us.deepseek.r1-v1:0":                                                 familyOther,
	} {
		if got := familyOf(id); got != want {
			t.Errorf("%s: %v, want %v", id, got, want)
		}
	}
}

func TestDocumentName(t *testing.T) {
	for in, want := range map[string]string{"a_b  c.txt": "a b c", "": "document-3", "../..": "document-3", "Q3 [final] (v2)-x.pdf": "Q3 [final] (v2)-x"} {
		if got := documentName(in, 3); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// fullRequest sets every member the encoder writes.
func fullRequest() *Request {
	img := &ImageBlock{Format: "png", Source: ImageSource{Bytes: []byte{1, 2}}}
	doc := &DocumentBlock{Format: "txt", Name: "d", Source: DocumentSource{Text: "t", S3Location: &S3Location{URI: "s3://b", BucketOwner: "o"}}}
	return &Request{
		Messages: []Message{
			{Role: RoleUser, Content: []ContentBlock{{Text: "<a>&\u2028"}, {Image: img}, {Document: doc}, {CachePoint: &CachePoint{Type: "default", TTL: "5m"}}, {Extra: map[string]jsontext.Value{"video": []byte(`{"x":1}`)}}}},
			{Role: RoleAssistant, Content: []ContentBlock{
				{ReasoningContent: &ReasoningContentBlock{ReasoningText: &ReasoningText{Text: "r", Signature: "s"}}},
				{ReasoningContent: &ReasoningContentBlock{RedactedContent: []byte{9}}},
				{ToolUse: &ToolUseBlock{ToolUseID: "t", Name: "n", Input: []byte(`{"a":[1,2]}`), Type: "server_tool_use"}},
			}},
			{Role: RoleUser, Content: []ContentBlock{{ToolResult: &ToolResultBlock{ToolUseID: "t", Status: "error", Type: "x", Content: []ToolResultContent{
				{Text: "x"}, {JSON: []byte(`{"k":true}`)}, {Image: img}, {Document: doc}, {Extra: map[string]jsontext.Value{"video": []byte(`{}`)}},
			}}}}},
		},
		System:          []SystemBlock{{Text: "s"}, {GuardContent: []byte(`{"text":{"text":"g"}}`)}, {CachePoint: &CachePoint{Type: "default"}}},
		InferenceConfig: &InferenceConfig{MaxTokens: 5, Temperature: ptr(0.25), TopP: ptr(1.0), StopSequences: []string{"x"}},
		ToolConfig: &ToolConfig{
			Tools: []Tool{
				{ToolSpec: &ToolSpec{Name: "n", Description: "d", InputSchema: ToolInputSchema{JSON: []byte(`{"type":"object"}`)}, Extra: map[string]jsontext.Value{"strict": []byte(`true`)}}},
				{CachePoint: &CachePoint{Type: "default"}},
				{Extra: map[string]jsontext.Value{"systemTool": []byte(`{"name":"nova_grounding"}`)}},
			},
			ToolChoice: &ToolChoice{Tool: &SpecificTool{Name: "n"}},
		},
		AdditionalModelRequestFields:      map[string]jsontext.Value{"b": []byte(`2`), "a": []byte(`{"x":1}`)},
		AdditionalModelResponseFieldPaths: []string{"/x"},
		OutputConfig:                      &OutputConfig{TextFormat: &OutputFormat{Type: "json_schema", Structure: OutputStructure{JSONSchema: JSONSchema{Schema: "{}", Name: "n", Description: "d"}}}},
		Extra:                             map[string]jsontext.Value{"requestMetadata": []byte(`{"k":"v"}`)},
	}
}

// TestEncodeRoundTrip checks the hand encoder against the struct tags:
// json.Marshal must match Encode, and reflective decoding must restore
// the request.
func TestEncodeRoundTrip(t *testing.T) {
	r := fullRequest()
	body := encode(t, r)
	viaMarshal, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(viaMarshal) != body {
		t.Fatalf("json.Marshal differs:\n%s\n%s", viaMarshal, body)
	}
	var back Request
	if err := json.Unmarshal([]byte(body), &back); err != nil {
		t.Fatal(err)
	}
	again := encode(t, &back)
	if again != body {
		t.Fatalf("round trip differs:\n%s\n%s", again, body)
	}
	if !reflect.DeepEqual(back.Messages[1], r.Messages[1]) || !reflect.DeepEqual(back.InferenceConfig, r.InferenceConfig) {
		t.Fatalf("decoded %+v", back.Messages[1])
	}
	if strings.Contains(body, `\u003c`) || !strings.Contains(body, "\u2028") {
		t.Fatalf("HTML-escaped body: %s", body)
	}
}

func TestEncodeErrors(t *testing.T) {
	for name, r := range map[string]*Request{
		"nan":      {InferenceConfig: &InferenceConfig{Temperature: ptr(nan())}},
		"bad raw":  {Messages: []Message{{Role: "user", Content: []ContentBlock{{ToolUse: &ToolUseBlock{Input: []byte(`{`)}}}}}},
		"bad more": {AdditionalModelRequestFields: map[string]jsontext.Value{"a": []byte(`[}`)}},
	} {
		if _, _, err := Encode(r); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func nan() float64 { var z float64; return z / z }

func TestEncodeEmpty(t *testing.T) {
	if got := encode(t, &Request{}); got != `{"messages":[]}` {
		t.Fatal(got)
	}
	if got := encode(t, &Request{Messages: []Message{{Role: "user", Content: []ContentBlock{{}}}}}); !bytes.Contains([]byte(got), []byte(`{"text":""}`)) {
		t.Fatal(got)
	}
}
