package converse

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
)

func mustEncode(t *testing.T, w *Request) string {
	t.Helper()
	b, release, err := encode(w, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	return string(b)
}

func convert(t *testing.T, r *fantasy.Request) string {
	t.Helper()
	w, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return mustEncode(t, w)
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
			fantasy.Request{Model: "us.amazon.nova-pro-v1:0", Messages: []fantasy.Message{fantasy.User("hi")},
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
			Options: []fantasy.Option{&Options{
				AdditionalModelRequestFields: map[string]jsontext.Value{"x": []byte(`1`)},
				Extra:                        map[string]jsontext.Value{"serviceTier": []byte(`{"type":"priority"}`)}}}},
			`{"messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"x":1},"serviceTier":{"type":"priority"}}`},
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
				{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producerFor(model), Type: "x", Data: []byte(`{}`)}},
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

// TestConvertHistoryToolStubs: the API refuses tool blocks without a
// toolConfig, so a history holding them declares a stub per named tool
// when the request has none.
func TestConvertHistoryToolStubs(t *testing.T) {
	call := func(id, name string) fantasy.Part {
		return fantasy.ToolCallPart(fantasy.ToolCall{ID: id, Name: name, Input: jsontext.Value(`{}`)})
	}
	result := func(id, name string) fantasy.Part {
		return fantasy.ToolResultPart(fantasy.ToolResult{CallID: id, Name: name, Parts: []fantasy.Part{fantasy.TextPart("ok")}})
	}
	history := []fantasy.Message{
		fantasy.User("hi"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{call("a", "read"), call("b", "grep"), call("c", "read")}},
		{Role: fantasy.RoleTool, Parts: []fantasy.Part{result("a", "read"), result("b", "grep"), result("c", "read")}},
	}
	stubs := `"toolConfig":{"tools":[{"toolSpec":{"name":"read","inputSchema":{"json":{"type":"object"}}}},{"toolSpec":{"name":"grep","inputSchema":{"json":{"type":"object"}}}}]}`
	full := `"toolConfig":{"tools":[{"toolSpec":{"name":"read","description":"Read.","inputSchema":{"json":{"type":"object"}}}}]}`
	for _, tc := range []struct {
		name   string
		msgs   []fantasy.Message
		tools  []fantasy.ToolSpec
		choice fantasy.ToolChoiceMode
		want   string // the toolConfig member, or "" for none
	}{
		{"no tools", history, nil, fantasy.ToolAuto, stubs},
		{"no tools, required choice kept", history, nil, fantasy.ToolRequired, strings.TrimSuffix(stubs, "}") + `,"toolChoice":{"any":{}}}`},
		{"none without tools", history, nil, fantasy.ToolNone, stubs},
		{"none keeps the request's tools", history, []fantasy.ToolSpec{{Name: "read", Description: "Read."}}, fantasy.ToolNone, full},
		{"results only", history[2:], nil, fantasy.ToolAuto, stubs},
		{"unnamed results", []fantasy.Message{{Role: fantasy.RoleTool, Parts: []fantasy.Part{result("a", "")}}}, nil, fantasy.ToolAuto, ""},
		{"no tool blocks", history[:1], nil, fantasy.ToolAuto, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := convert(t, &fantasy.Request{Model: "us.amazon.nova-pro-v1:0", Messages: tc.msgs, Tools: tc.tools, ToolChoice: fantasy.ToolChoice{Mode: tc.choice}})
			_, cfg, _ := strings.Cut(got, `"toolConfig":`)
			if cfg != "" {
				cfg = `"toolConfig":` + strings.TrimSuffix(cfg, "}")
			}
			if cfg != tc.want {
				t.Fatalf("\n got %s\nwant %s", cfg, tc.want)
			}
		})
	}
}

func TestBaseModel(t *testing.T) {
	const claude = "anthropic.claude-haiku-4-5-20251001-v1:0"
	for _, id := range []string{
		claude,
		"us." + claude, "eu." + claude, "apac." + claude, "jp." + claude, "au." + claude, "global." + claude, "us-gov." + claude,
		"arn:aws:bedrock:us-east-1::foundation-model/" + claude,
		"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us." + claude,
	} {
		if got := baseModel(id); got != claude {
			t.Errorf("%s: %s", id, got)
		}
	}
	for id, want := range map[string]string{
		"amazon.nova-micro-v1:0":          "amazon.nova-micro-v1:0", // vendor, not a geography
		"deepseek.v3.2":                   "deepseek.v3.2",
		"mistral.ministral-3-8b-instruct": "mistral.ministral-3-8b-instruct",
		"arn:aws:bedrock:us-east-1:1:application-inference-profile/abc123": "abc123",
		"m": "m",
	} {
		if got := baseModel(id); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
}

// TestConvertReasoningAcrossProfiles: signed reasoning is replayed when
// the same model is named through another profile, and dropped for another
// model.
func TestConvertReasoningAcrossProfiles(t *testing.T) {
	const claude = "anthropic.claude-haiku-4-5-20251001-v1:0"
	signed := func(producer string) fantasy.Message {
		return fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "hm", Signature: []byte("sig"), Producer: producer}},
			fantasy.TextPart("ok"),
		}}
	}
	for producer, kept := range map[string]bool{
		producerFor("us." + claude):                                          true,
		producerFor("global."+claude) + "#t":                                 true,
		producerFor("arn:aws:bedrock:us-east-1::foundation-model/" + claude): true,
		producerFor("us.anthropic.claude-sonnet-4-5-20250929-v1:0"):          false,
		"messages:" + claude:                                                 false,
		"converse":                                                           false,
	} {
		got := convert(t, &fantasy.Request{Model: "global." + claude, Messages: []fantasy.Message{fantasy.User("hi"), signed(producer)}})
		if strings.Contains(got, `"signature":"sig"`) != kept {
			t.Errorf("%s: kept %v: %s", producer, !kept, got)
		}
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
		if _, err := NewRequest(&req, nil); fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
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
		AdditionalModelRequestFields: map[string]jsontext.Value{"b": []byte(`2`), "a": []byte(`{"x":1}`)},
		OutputConfig:                 &OutputConfig{TextFormat: &OutputFormat{Type: "json_schema", Structure: OutputStructure{JSONSchema: JSONSchema{Schema: "{}", Name: "n", Description: "d"}}}},
		Extra:                        map[string]jsontext.Value{"requestMetadata": []byte(`{"k":"v"}`)},
	}
}

// TestEncodeRoundTrip checks the hand encoder against the struct tags:
// json.Marshal must match Encode, and reflective decoding must restore
// the request.
func TestEncodeRoundTrip(t *testing.T) {
	r := fullRequest()
	body := mustEncode(t, r)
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
	again := mustEncode(t, &back)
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
		if _, _, err := encode(r, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func nan() float64 { var z float64; return z / z }

func TestEncodeEmpty(t *testing.T) {
	if got := mustEncode(t, &Request{}); got != `{"messages":[]}` {
		t.Fatal(got)
	}
	if got := mustEncode(t, &Request{Messages: []Message{{Role: "user", Content: []ContentBlock{{}}}}}); !bytes.Contains([]byte(got), []byte(`{"text":""}`)) {
		t.Fatal(got)
	}
}

// TestEffortScale pins every fantasy.Effort to its wire level, so a new
// level cannot fall through to the default unnoticed.
func TestEffortScale(t *testing.T) {
	want := map[fantasy.Effort]string{
		fantasy.EffortAuto:    "8192 medium",
		fantasy.EffortNone:    "8192 medium",
		fantasy.EffortMinimal: "1024 low",
		fantasy.EffortLow:     "2048 low",
		fantasy.EffortMedium:  "8192 medium",
		fantasy.EffortHigh:    "16384 high",
		fantasy.EffortXHigh:   "24576 high",
		fantasy.EffortMax:     "32768 high",
	}
	for e := fantasy.EffortAuto; e <= fantasy.EffortMax; e++ {
		w, ok := want[e]
		if !ok {
			t.Fatalf("effort %d has no expectation", e)
		}
		if got := strconv.Itoa(wire.AnthropicBudget(e)) + " " + effortLevel(e); got != w {
			t.Errorf("effort %d: %v, want %v", e, got, w)
		}
	}
}

// TestConvertHistoryManyToolNames: a history that names tools in every
// turn declares each once, in order (a set, not a scan per name).
func TestConvertHistoryManyToolNames(t *testing.T) {
	const n = 1000
	parts := make([]fantasy.Part, 0, n)
	for i := 0; i < n; i++ {
		parts = append(parts, fantasy.ToolCallPart(fantasy.ToolCall{ID: "c" + strconv.Itoa(i), Name: "tool" + strconv.Itoa(i%10), Input: jsontext.Value(`{}`)}))
	}
	got := convert(t, &fantasy.Request{Model: "us.amazon.nova-pro-v1:0", Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: parts}}})
	_, cfg, _ := strings.Cut(got, `"toolConfig":`)
	if cfg == "" {
		t.Fatalf("no toolConfig: %s", got)
	}
	prev := -1
	for i := 0; i < 10; i++ {
		name := `"name":"tool` + strconv.Itoa(i) + `"`
		if c := strings.Count(cfg, name); c != 1 {
			t.Fatalf("tool%d declared %d times in %s", i, c, cfg)
		}
		at := strings.Index(cfg, name)
		if at < prev {
			t.Fatalf("tool%d declared out of order: %s", i, cfg)
		}
		prev = at
	}
}

// quadratic reports whether run, given 8 times the size n, takes near 64
// times as long rather than near 8. A busy machine can make any one timing
// look bad, so only a ratio that holds over many tries counts.
func quadratic(n int, run func(n int) func()) bool {
	timed := func(f func()) time.Duration {
		start := time.Now()
		f()
		return time.Since(start)
	}
	small, large := run(n), run(8*n)
	a, b := timed(small), timed(large)
	for range 20 {
		// Windows' system clock can read 0 for sub-millisecond runs; floor a
		// so a 0ns measurement never trips b >= 30*0.
		if b < 30*max(a, 500*time.Microsecond) {
			return false
		}
		a, b = min(a, timed(small)), min(b, timed(large))
	}
	return b >= 30*max(a, 500*time.Microsecond)
}

// TestToolNamesScale: noting the distinct tools of a history costs their
// number, not the square of it.
func TestToolNamesScale(t *testing.T) {
	if quadratic(1500, func(n int) func() {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("tool_name_%06d", i)
		}
		return func() {
			var c converter
			for _, name := range names {
				c.tool(name)
			}
		}
	}) {
		t.Error("the time grows with the square of the number of tools")
	}
}
