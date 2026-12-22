package openrouter_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/openrouter"
	"charm.land/fantasy/v2/api/chatcompletions"
)

type capture struct {
	body  []byte
	reply string // SSE body; "" means a one-word answer
	req   *http.Request
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.body, _ = io.ReadAll(r.Body)
	c.req = r
	body := c.reply
	if body == "" {
		body = "data: {\"id\":\"g\",\"model\":\"m\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// send returns the top-level members of the body sent for req.
func send(t *testing.T, req *fantasy.Request) map[string]jsontext.Value {
	t.Helper()
	rt := &capture{}
	c := openrouter.New("k")
	c.Transport.HTTP = &http.Client{Transport: rt}
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	var m map[string]jsontext.Value
	if err := json.Unmarshal(rt.body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestOptions(t *testing.T) {
	no := false
	tests := []struct {
		name string
		req  fantasy.Request
		want map[string]string // member → JSON; "" means absent
	}{
		{"defaults", fantasy.Request{},
			map[string]string{"usage": `{"include":true}`, "reasoning": "", "provider": "", "reasoning_effort": ""}},
		{"effort", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}},
			map[string]string{"reasoning": `{"effort":"high"}`, "reasoning_effort": ""}},
		{"budget", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Budget: 2048}},
			map[string]string{"reasoning": `{"max_tokens":2048}`}},
		{"typed", fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}, Options: []fantasy.Option{&openrouter.Options{
			Reasoning: &openrouter.Reasoning{Effort: "low", Exclude: true},
			Provider:  &openrouter.Provider{Order: []string{"anthropic", "amazon-bedrock"}, AllowFallbacks: &no, Sort: "latency", Only: []string{"anthropic"}},
			OmitUsage: true,
		}}}, map[string]string{
			"reasoning": `{"effort":"low","exclude":true}`,
			"provider":  `{"order":["anthropic","amazon-bedrock"],"allow_fallbacks":false,"only":["anthropic"],"sort":"latency"}`,
			"usage":     "",
		}},
		{"extra wins", fantasy.Request{Options: []fantasy.Option{&openrouter.Options{Provider: &openrouter.Provider{Sort: "price"}},
			&chatcompletions.Options{Extra: map[string]jsontext.Value{"provider": jsontext.Value(`{"sort":"throughput"}`), "usage": jsontext.Value(`{"include":false}`)}}}},
			map[string]string{"provider": `{"sort":"throughput"}`, "usage": `{"include":false}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.req.Model = "anthropic/claude-haiku-4.5"
			tt.req.Messages = []fantasy.Message{fantasy.User("hi")}
			got := send(t, &tt.req)
			for k, v := range tt.want {
				if string(got[k]) != v {
					t.Errorf("%s: got %s, want %s", k, got[k], v)
				}
			}
		})
	}
}

// reasoningTurn is an assistant turn holding reasoning from model, with
// a cache hint on its text.
func reasoningTurn(model string) []fantasy.Message {
	think := fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{
		Text: "hmm", Signature: []byte("SIG"), Producer: fantasy.ProducerOf("openrouter/anthropic-claude-v1", model)}}
	answer := fantasy.TextPart("hello")
	answer.Cache = &fantasy.CacheHint{}
	return []fantasy.Message{fantasy.User("hi"), {Role: fantasy.RoleAssistant, Parts: []fantasy.Part{think, answer}}, fantasy.User("again")}
}

func TestReplay(t *testing.T) {
	claude := "anthropic/claude-haiku-4.5"
	var msgs []map[string]jsontext.Value
	json.Unmarshal(send(t, &fantasy.Request{Model: claude, Messages: reasoningTurn(claude)})["messages"], &msgs)
	want := `[{"type":"reasoning.text","text":"hmm","signature":"SIG","format":"anthropic-claude-v1","index":0}]`
	if string(msgs[1]["reasoning_details"]) != want || string(msgs[1]["cache_control"]) != `{"type":"ephemeral"}` {
		t.Errorf("same model: %s", msgs[1])
	}
	// Another model gets neither the signature nor reasoning_content, and
	// a non-Claude model no cache hints.
	json.Unmarshal(send(t, &fantasy.Request{Model: "openai/gpt-5", Messages: reasoningTurn(claude)})["messages"], &msgs)
	if len(msgs[1]) != 2 || msgs[1]["content"] == nil {
		t.Errorf("other model: %s", msgs[1])
	}
	// The same model through another gateway does not match either.
	turn := reasoningTurn(claude)
	turn[1].Parts[0].Reasoning.Producer = fantasy.ProducerOf("vercel/anthropic-claude-v1", claude)
	json.Unmarshal(send(t, &fantasy.Request{Model: claude, Messages: turn})["messages"], &msgs)
	if msgs[1]["reasoning_details"] != nil {
		t.Errorf("other gateway: %s", msgs[1])
	}
}

// TestLateSignature: Anthropic may sign a thinking block after the tool
// call that closed it. The stream keeps two parts; the replay sends one
// signed block.
func TestLateSignature(t *testing.T) {
	const model = "anthropic/claude-haiku-4.5"
	chunk := func(delta string) string {
		return `data: {"id":"g","model":"anthropic/claude-4.5-haiku","choices":[{"index":0,"delta":{` + delta + `}}]}` + "\n\n"
	}
	rt := &capture{reply: chunk(`"reasoning":"Let me ","reasoning_details":[{"type":"reasoning.text","text":"Let me ","format":"anthropic-claude-v1","index":0}]`) +
		chunk(`"reasoning":"check.","reasoning_details":[{"type":"reasoning.text","text":"check.","format":"anthropic-claude-v1","index":0}]`) +
		chunk(`"tool_calls":[{"index":0,"id":"toolu_1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Rome\"}"}}]`) +
		chunk(`"reasoning_details":[{"type":"reasoning.text","text":"","signature":"SIG","format":"anthropic-claude-v1","index":0}]`) +
		`data: {"id":"g","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"}
	c := openrouter.New("k")
	c.Transport.HTTP = &http.Client{Transport: rt}
	req := &fantasy.Request{Model: model, Messages: []fantasy.Message{fantasy.User("weather?")},
		Tools: []fantasy.ToolSpec{{Name: "weather", Schema: jsontext.Value(`{"type":"object"}`)}}}
	resp, err := fantasy.Generate(t.Context(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, p := range resp.Message.Parts {
		k := p.Kind.String()
		if r := p.Reasoning; r != nil {
			k += "(" + r.Text + "|" + string(r.Signature) + ")"
		}
		kinds = append(kinds, k)
	}
	if got := strings.Join(kinds, " "); got != "reasoning(Let me check.|) tool_call reasoning(|SIG)" {
		t.Fatalf("parts: %s", got)
	}
	rt.reply = ""
	req.Messages = append(req.Messages, resp.Message, fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{
		fantasy.ToolResultPart(fantasy.ToolResult{CallID: "toolu_1", Name: "weather", Parts: []fantasy.Part{fantasy.TextPart("hot")}})}})
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Messages []map[string]jsontext.Value `json:"messages"`
	}
	if err := json.Unmarshal(rt.body, &body); err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"reasoning.text","text":"Let me check.","signature":"SIG","format":"anthropic-claude-v1","index":0}]`
	if got := string(body.Messages[1]["reasoning_details"]); got != want {
		t.Fatalf("replay\n got %s\nwant %s", got, want)
	}
}

func TestToolCache(t *testing.T) {
	tools := func() []fantasy.ToolSpec {
		return []fantasy.ToolSpec{
			{Name: "a", Schema: jsontext.Value(`{"type":"object"}`)},
			{Name: "b", Schema: jsontext.Value(`{"type":"object"}`), Cache: &fantasy.CacheHint{TTL: time.Hour}},
		}
	}
	for model, want := range map[string]string{
		"anthropic/claude-sonnet-4": `{"type":"ephemeral","ttl":"1h"}`,
		"openai/gpt-5":              "",
	} {
		var ts []map[string]jsontext.Value
		json.Unmarshal(send(t, &fantasy.Request{Model: model, Messages: []fantasy.Message{fantasy.User("hi")}, Tools: tools()})["tools"], &ts)
		if len(ts) != 2 || ts[0]["cache_control"] != nil || string(ts[1]["cache_control"]) != want {
			t.Errorf("%s: tools %s", model, ts)
		}
	}
}

// TestSplitItemID: a tool call splits an OpenAI reasoning item into a
// summary part and an encrypted part with the same id; the replay sends the
// id once, on the encrypted element.
func TestSplitItemID(t *testing.T) {
	chunk := func(delta string) string {
		return `data: {"id":"g","model":"openai/gpt-5","choices":[{"index":0,"delta":{` + delta + `}}]}` + "\n\n"
	}
	rt := &capture{reply: chunk(`"reasoning":"thinking","reasoning_details":[{"type":"reasoning.summary","summary":"thinking","id":"rs_1","format":"openai-responses-v1","index":0}]`) +
		chunk(`"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"weather","arguments":"{}"}}]`) +
		chunk(`"reasoning_details":[{"type":"reasoning.encrypted","data":"ENC","id":"rs_1","format":"openai-responses-v1","index":0}]`) +
		`data: {"id":"g","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"}
	c := openrouter.New("k")
	c.Transport.HTTP = &http.Client{Transport: rt}
	req := &fantasy.Request{Model: "openai/gpt-5", Messages: []fantasy.Message{fantasy.User("weather?")},
		Tools: []fantasy.ToolSpec{{Name: "weather", Schema: jsontext.Value(`{"type":"object"}`)}}}
	resp, err := fantasy.Generate(t.Context(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, p := range resp.Message.Parts {
		s := p.Kind.String()
		if r := p.Reasoning; r != nil {
			s += "(" + r.Text + "|" + r.ID + "|" + string(r.Encrypted) + ")"
		}
		parts = append(parts, s)
	}
	if got := strings.Join(parts, " "); got != "reasoning(thinking|rs_1|) tool_call reasoning(|rs_1|ENC)" {
		t.Fatalf("parts: %s", got)
	}
	rt.reply = ""
	req.Messages = append(req.Messages, resp.Message, fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{
		fantasy.ToolResultPart(fantasy.ToolResult{CallID: "call_1", Name: "weather", Parts: []fantasy.Part{fantasy.TextPart("hot")}})}})
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Messages []map[string]jsontext.Value `json:"messages"`
	}
	if err := json.Unmarshal(rt.body, &body); err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"reasoning.summary","summary":"thinking","format":"openai-responses-v1","index":0},{"type":"reasoning.encrypted","data":"ENC","id":"rs_1","format":"openai-responses-v1","index":0}]`
	if got := string(body.Messages[1]["reasoning_details"]); got != want {
		t.Fatalf("replay\n got %s\nwant %s", got, want)
	}
}

// TestProducerSanitizes: ":" and "#" delimit a Producer's parts, so a
// format carrying them is written with "_" in their place, exactly as the
// decoder's producer does; before, Producer("a:b", m) built a Producer
// that split into other parts and never matched on replay.
func TestProducerSanitizes(t *testing.T) {
	for format, safe := range map[string]string{
		openrouter.FormatAnthropic: openrouter.FormatAnthropic,
		"anthropic-claude-v1:x":    "anthropic-claude-v1_x",
		"a:b#c":                    "a_b_c",
		"##":                       "__",
	} {
		if got, want := openrouter.Producer(format, "m"), fantasy.ProducerOf(openrouter.Name+"/"+safe, "m"); got != want {
			t.Errorf("Producer(%q) = %q, want %q", format, got, want)
		}
	}
}
