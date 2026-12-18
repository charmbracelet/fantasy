package responses

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
)

func encodeJSON(t *testing.T, r *fantasy.Request, opts *Options) string {
	t.Helper()
	w, err := NewRequest(r, opts)
	if err != nil {
		t.Fatal(err)
	}
	b, release, err := encode(w, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	// Encode and json.Marshal must agree byte for byte.
	if m, err := json.Marshal(w); err != nil || string(m) != string(b) {
		t.Fatalf("Marshal differs (%v):\n%s\n%s", err, m, b)
	}
	return string(b)
}

func sameJSON(t *testing.T, got, want string) {
	t.Helper()
	for _, d := range cassette.BodyDiff([]byte(got), []byte(want)) {
		t.Error(d)
	}
}

const producer = "responses:gpt-x"

func reasoningPart(id, enc, text, prod string) fantasy.Part {
	return fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: text, ID: id, Encrypted: []byte(enc), Producer: prod}}
}

func TestConvertReplay(t *testing.T) {
	call := fantasy.ToolCallPart(fantasy.ToolCall{ID: "call_1", Name: "add", Input: jsontext.Value(`{"a":1}`)})
	cut := fantasy.ToolCallPart(fantasy.ToolCall{ID: "call_2", Name: "note", Input: jsontext.Value(`"{\"t\":\"1,"`), Invalid: true})
	r := &fantasy.Request{
		Model:     "gpt-x",
		System:    []fantasy.Part{fantasy.TextPart("Be terse.")},
		Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh},
		Tools:     []fantasy.ToolSpec{{Name: "add", Schema: jsontext.Value(`{"type":"object"}`)}},
		Output:    &fantasy.OutputSchema{Name: "out", Schema: jsontext.Value(`{"type":"object"}`)},
		Messages: []fantasy.Message{
			fantasy.User("q"),
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
				reasoningPart("rs_1", "enc1", "sum", producer),
				call,
				reasoningPart("rs_1", "enc1", "sum", producer),        // duplicate: once
				reasoningPart("rs_x", "other", "", "responses:gpt-y"), // other model: dropped
				reasoningPart("", "", "plain", producer),              // nothing to replay statelessly
				reasoningPart("rs_2", "enc2", "", producer),
				cut,
			}},
			{Role: fantasy.RoleTool, Parts: []fantasy.Part{
				fantasy.ToolResultPart(fantasy.ToolResult{CallID: "call_1", Parts: []fantasy.Part{fantasy.TextPart("2")}}),
				fantasy.ToolResultPart(fantasy.ToolResult{CallID: "call_2", IsError: true, Parts: []fantasy.Part{fantasy.TextPart("cut off"), fantasy.FilePart("image/png", []byte{1})}}),
			}},
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.TextPart("done")}},
		},
	}
	got := encodeJSON(t, r, nil)
	sameJSON(t, got, `{"model":"gpt-x","instructions":"Be terse.","input":[
		{"role":"user","content":[{"type":"input_text","text":"q"}]},
		{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"sum"}],"encrypted_content":"enc1"},
		{"type":"function_call","call_id":"call_1","name":"add","arguments":"{\"a\":1}"},
		{"type":"reasoning","id":"rs_2","summary":[],"encrypted_content":"enc2"},
		{"type":"function_call","call_id":"call_2","name":"note","arguments":"{\"t\":\"1,"},
		{"type":"function_call_output","call_id":"call_1","output":"2"},
		{"type":"function_call_output","call_id":"call_2","output":"cut off"},
		{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AQ=="}]},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}],
		"tools":[{"type":"function","name":"add","parameters":{"type":"object"}}],"tool_choice":"auto",
		"reasoning":{"effort":"high","summary":"auto"},
		"text":{"format":{"type":"json_schema","name":"out","schema":{"type":"object"}}},
		"include":["reasoning.encrypted_content"],"store":false}`)
}

func TestConvertOptions(t *testing.T) {
	yes, no := true, false
	temp := 0.5
	r := &fantasy.Request{
		Model: "m", MaxTokens: 100, Temperature: &temp,
		System:     []fantasy.Part{fantasy.TextPart("a"), fantasy.TextPart("b")},
		ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "f"},
		Tools:      []fantasy.ToolSpec{{Name: "f"}},
		Messages:   []fantasy.Message{fantasy.User("hi")},
		Extra:      map[string]jsontext.Value{"truncation": jsontext.Value(`"auto"`), "store": jsontext.Value(`true`)},
	}
	got := encodeJSON(t, r, &Options{
		SystemRole: "developer", StrictTools: &yes, ParallelToolCalls: &no, User: "u", SafetyIdentifier: "s",
		PromptCacheKey: "k", ServiceTier: "flex", Effort: "minimal", Verbosity: "low", MaxToolCalls: 2,
		Tools: []Tool{{Type: "web_search", Extra: map[string]jsontext.Value{"search_context_size": jsontext.Value(`"low"`)}}},
	})
	sameJSON(t, got, `{"model":"m","input":[{"role":"developer","content":"a\n\nb"},{"role":"user","content":[{"type":"input_text","text":"hi"}]}],
		"tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}},"strict":true},{"type":"web_search","search_context_size":"low"}],
		"tool_choice":{"type":"function","name":"f"},"parallel_tool_calls":false,"max_output_tokens":100,"max_tool_calls":2,"temperature":0.5,
		"reasoning":{"effort":"minimal","summary":"auto"},"text":{"verbosity":"low"},"store":true,"user":"u","safety_identifier":"s","prompt_cache_key":"k","service_tier":"flex","truncation":"auto"}`)
}

func TestConvertStored(t *testing.T) {
	yes := true
	r := &fantasy.Request{Model: "gpt-x", Reasoning: &fantasy.ReasoningConfig{}, Messages: []fantasy.Message{
		fantasy.User("q"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{reasoningPart("rs_1", "", "sum", producer), fantasy.TextPart("a")}},
	}}
	// Stored: the reasoning item goes back by id, and no include is added.
	sameJSON(t, encodeJSON(t, r, &Options{Store: &yes}), `{"model":"gpt-x","input":[{"role":"user","content":[{"type":"input_text","text":"q"}]},
		{"type":"reasoning","id":"rs_1","summary":[]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]}],
		"reasoning":{"summary":"auto"},"store":true}`)
	// Raw reasoning text goes back only when asked, without the id.
	got := encodeJSON(t, r, &Options{ReplayReasoning: true})
	if !strings.Contains(got, `{"type":"reasoning","content":[{"type":"reasoning_text","text":"sum"}],"summary":[]}`) {
		t.Errorf("%s", got)
	}
}

func TestConvertErrors(t *testing.T) {
	topK := 3
	asst := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.TextPart("a")}}
	for name, tc := range map[string]struct {
		r     fantasy.Request
		opts  *Options
		param string
	}{
		"stop":                 {fantasy.Request{Stop: []string{"x"}}, nil, "stop"},
		"top_k":                {fantasy.Request{TopK: &topK}, nil, "top_k"},
		"previous and history": {fantasy.Request{Messages: []fantasy.Message{fantasy.User("q"), asst}}, &Options{PreviousResponseID: "resp_1"}, "previous_response_id"},
		"named without name":   {fantasy.Request{ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolNamed}}, nil, "tool_choice"},
		"system file":          {fantasy.Request{System: []fantasy.Part{fantasy.FilePart("image/png", nil)}}, nil, "instructions"},
		"audio":                {fantasy.Request{Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.FilePart("audio/wav", nil)}}}}, nil, "input"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewRequest(&tc.r, tc.opts)
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != tc.param {
				t.Fatalf("%#v", err)
			}
		})
	}
}

// TestPreviousResponse covers continuing a stored parent: store applies to
// the new response only, and tool results may answer the parent's calls.
func TestPreviousResponse(t *testing.T) {
	yes := true
	result := fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: "call_1", Parts: []fantasy.Part{fantasy.TextPart("2")}})}}
	for name, tc := range map[string]struct {
		msgs  []fantasy.Message
		store *bool
		want  string
	}{
		"user turn, unstored": {[]fantasy.Message{fantasy.User("next")}, nil,
			`{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"next"}]}],"store":false,"previous_response_id":"resp_1"}`},
		"tool results, stored": {[]fantasy.Message{result, fantasy.User("and then?")}, &yes,
			`{"model":"m","input":[{"type":"function_call_output","call_id":"call_1","output":"2"},{"role":"user","content":[{"type":"input_text","text":"and then?"}]}],"store":true,"previous_response_id":"resp_1"}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := &fantasy.Request{Model: "m", Messages: tc.msgs}
			sameJSON(t, encodeJSON(t, r, &Options{PreviousResponseID: "resp_1", Store: tc.store}), tc.want)
		})
	}
}

// TestReasoningConfig checks include follows the effective reasoning
// config, whichever of Request.Reasoning and Options.Effort set it.
func TestReasoningConfig(t *testing.T) {
	yes := true
	none := &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}
	for name, tc := range map[string]struct {
		rc   *fantasy.ReasoningConfig
		opts Options
		want string
	}{
		"effort option alone":    {nil, Options{Effort: "xhigh"}, `"reasoning":{"effort":"xhigh","summary":"auto"},"include":["reasoning.encrypted_content"]`},
		"effort overrides none":  {none, Options{Effort: "low"}, `"reasoning":{"effort":"low","summary":"auto"},"include":["reasoning.encrypted_content"]`},
		"none":                   {none, Options{}, `"reasoning":{"effort":"none"},"store"`},
		"none with summary none": {none, Options{ReasoningSummary: "none"}, `"reasoning":{"effort":"none"},"store"`},
		"none overrides level":   {&fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}, Options{Effort: "none"}, `"reasoning":{"effort":"none"},"store"`},
		"default level":          {&fantasy.ReasoningConfig{}, Options{}, `"reasoning":{"summary":"auto"},"include":["reasoning.encrypted_content"]`},
		"summary none":           {&fantasy.ReasoningConfig{}, Options{ReasoningSummary: "none"}, `"reasoning":{},"include":["reasoning.encrypted_content"]`},
		"stored":                 {nil, Options{Effort: "low", Store: &yes}, `"reasoning":{"effort":"low","summary":"auto"},"store":true`},
		"include not doubled":    {&fantasy.ReasoningConfig{}, Options{Include: []string{includeEncryptedReasoning}}, `"include":["reasoning.encrypted_content"],"store"`},
	} {
		t.Run(name, func(t *testing.T) {
			got := encodeJSON(t, &fantasy.Request{Model: "m", Reasoning: tc.rc}, &tc.opts)
			if !strings.Contains(got, tc.want) {
				t.Errorf("%s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestFiles(t *testing.T) {
	r := &fantasy.Request{Model: "m", Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{
		fantasy.FilePart("application/pdf", []byte("%PDF")),
		{Kind: fantasy.PartFile, File: &fantasy.File{MediaType: "image/jpeg", URL: "https://x/y.jpg"}},
		fantasy.FilePart("text/plain", []byte("notes")),
	}}}}
	sameJSON(t, encodeJSON(t, r, nil), `{"model":"m","input":[{"role":"user","content":[
		{"type":"input_file","file_data":"data:application/pdf;base64,JVBERg==","filename":"document.pdf"},
		{"type":"input_image","image_url":"https://x/y.jpg"},{"type":"input_text","text":"notes"}]}],"store":false}`)
}

// TestRequestRoundTrip decodes an encoded request with json.Unmarshal (the
// server direction) and encodes it again.
func TestRequestRoundTrip(t *testing.T) {
	in := `{"model":"m","input":[{"role":"user","content":"hi"},{"type":"reasoning","id":"rs","summary":[],"encrypted_content":"e"},` +
		`{"type":"web_search_call","id":"ws","status":"completed","action":{"type":"search"}},{"type":"function_call","call_id":"c","name":"n","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"c","output":"ok"}],"tool_choice":{"type":"function","name":"n"},"store":false,"stream":true,"x":[1]}`
	var r Request
	if err := json.Unmarshal([]byte(in), &r); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(&r)
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, string(b), in)
}

// TestEffortScale pins every fantasy.Effort to its wire level, so a new
// level cannot fall through to the default unnoticed.
func TestEffortScale(t *testing.T) {
	want := map[fantasy.Effort]string{
		fantasy.EffortDefault: "",
		fantasy.EffortNone:    "none",
		fantasy.EffortMinimal: "minimal",
		fantasy.EffortLow:     "low",
		fantasy.EffortMedium:  "medium",
		fantasy.EffortHigh:    "high",
		fantasy.EffortXHigh:   "xhigh",
		fantasy.EffortMax:     "xhigh",
	}
	for e := fantasy.EffortDefault; e <= fantasy.EffortMax; e++ {
		w, ok := want[e]
		if !ok {
			t.Fatalf("effort %d has no expectation", e)
		}
		if got := effort(e); got != w {
			t.Errorf("effort %d: %v, want %v", e, got, w)
		}
	}
}
