package gateway

import (
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/providertest"
	"charm.land/fantasy/v2/transport"
)

type sseRT struct {
	body string
	sent []byte
}

func (b *sseRT) RoundTrip(r *http.Request) (*http.Response, error) {
	b.sent, _ = io.ReadAll(r.Body)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(b.body)), Request: r}, nil
}

// FuzzStream interleaves arbitrary reasoning_details payloads with
// content and a tool call, runs them through a client with the gateway
// hooks under the stream contract checker, then replays the message.
func FuzzStream(f *testing.F) {
	f.Add(`[{"type":"reasoning.text","text":"a","format":"anthropic-claude-v1"}]`, `[{"type":"reasoning.text","text":"","signature":"S","format":"anthropic-claude-v1"}]`, `[{"type":"reasoning.encrypted","data":"D","format":"google-gemini-v1"}]`, uint8(2))
	f.Add(`[{"type":"reasoning.summary","summary":"s","format":"openai-responses-v1","index":0},{"type":"reasoning.summary","summary":"t","format":"openai-responses-v1","index":1}]`, `[{"type":"reasoning.encrypted","data":"E","id":"rs","format":"openai-responses-v1"}]`, `null`, uint8(1))
	f.Add(`[{"text":"x"}]`, `[{"text":"y","format":"other"}]`, `[]`, uint8(7))
	f.Fuzz(func(t *testing.T, d1, d2, d3 string, order uint8) {
		chunk := func(delta string, finish string) string {
			return `data: {"id":"g","model":"m","choices":[{"index":0,"delta":{` + delta + `}` + finish + `}]}` + "\n\n"
		}
		var body strings.Builder
		body.WriteString(chunk(`"reasoning_details":`+d1, ""))
		if order&1 != 0 {
			body.WriteString(chunk(`"content":"x"`, ""))
		}
		if order&2 != 0 {
			body.WriteString(chunk(`"tool_calls":[{"index":0,"id":"t","function":{"name":"f","arguments":"{}"}}]`, ""))
		}
		body.WriteString(chunk(`"reasoning":"r","reasoning_details":`+d2, ""))
		if order&4 != 0 {
			body.WriteString(chunk(`"reasoning":"plain"`, ""))
		}
		body.WriteString(chunk(`"reasoning_details":`+d3, `,"finish_reason":"stop"`))
		rt := &sseRT{body: body.String()}
		c := &chatcompletions.Client{
			Client: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: rt}},
			Adapter: chatcompletions.Adapter{Hooks: func(req *fantasy.Request) chatcompletions.Hooks {
				return Hooks("gw", req, nil)
			}},
		}
		m := providertest.Check(t, "gw", c)
		req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
		resp, err := fantasy.Collect(m.Stream(t.Context(), req))
		if err != nil {
			return
		}
		// Whatever came back replays as a valid body, crypto intact.
		req.Messages = append(req.Messages, resp.Message, fantasy.User("more"))
		for range m.Stream(t.Context(), req) {
		}
		if !jsontext.Value(rt.sent).IsValid() {
			t.Fatalf("replayed body is not JSON: %s", rt.sent)
		}
		for _, p := range resp.Message.Parts {
			if r := p.Reasoning; r != nil && len(r.Encrypted) > 0 && !strings.Contains(string(rt.sent), string(jsontext.Value(`"`+string(r.Encrypted)+`"`))) {
				if q, _ := jsontext.AppendQuote(nil, string(r.Encrypted)); !strings.Contains(string(rt.sent), string(q)) {
					t.Fatalf("encrypted %q not replayed in %s", r.Encrypted, rt.sent)
				}
			}
		}
	})
}
