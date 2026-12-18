package openrouter_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/openrouter"
)

type capture struct{ body []byte }

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.body, _ = io.ReadAll(r.Body)
	body := "data: {\"id\":\"g\",\"model\":\"m\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// send returns the top-level members of the body sent for req.
func send(t *testing.T, req *fantasy.Request) map[string]jsontext.Value {
	t.Helper()
	rt := &capture{}
	c := openrouter.New("k")
	c.HTTP = &http.Client{Transport: rt}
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
		{"extra wins", fantasy.Request{Options: []fantasy.Option{&openrouter.Options{Provider: &openrouter.Provider{Sort: "price"}}},
			Extra: map[string]jsontext.Value{"provider": jsontext.Value(`{"sort":"throughput"}`), "usage": jsontext.Value(`{"include":false}`)}},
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
