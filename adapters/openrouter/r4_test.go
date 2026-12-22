package openrouter_test

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/openrouter"
)

type cannedReply struct {
	status      int
	ctype, body string
}

func (c cannedReply) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: c.status, Header: http.Header{"Content-Type": {c.ctype}}, Body: io.NopCloser(strings.NewReader(c.body)), Request: r}, nil
}

// TestUpstreamError: "Provider returned error" says nothing, so the error
// takes its kind and message from metadata.raw, the upstream's own body,
// whether it comes as a status, a stream chunk, an error event or a reply.
func TestUpstreamError(t *testing.T) {
	quoted := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	const overflow = `{"error":{"message":"prompt is too long: 215000 tokens > 200000 maximum"}}`
	for _, c := range []struct {
		name, code, raw string
		kind            fantasy.ErrorKind
		message, wire   string
	}{
		{"raw string", "400", quoted(overflow), fantasy.ErrContextOverflow, "prompt is too long: 215000 tokens > 200000 maximum", "400"},
		{"raw object", "400", overflow, fantasy.ErrContextOverflow, "prompt is too long: 215000 tokens > 200000 maximum", "400"},
		{"anthropic", "400", quoted(`{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid ` + "`signature` in `thinking`" + ` block"}}`),
			fantasy.ErrReasoningRejected, "messages.1.content.0: Invalid `signature` in `thinking` block", "invalid_request_error"},
		{"inner code", "400", quoted(`{"error":{"message":"m","type":"invalid_request_error","code":"context_length_exceeded"}}`), fantasy.ErrContextOverflow, "m", "context_length_exceeded"},
		{"inner type", "502", quoted(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`), fantasy.ErrOverloaded, "Overloaded", "overloaded_error"},
		{"top-level message", "400", quoted(`{"message":"Input is too long for requested model."}`), fantasy.ErrContextOverflow, "Input is too long for requested model.", "400"},
		{"plain text", "429", quoted("m:free is temporarily rate-limited upstream"), fantasy.ErrRateLimit, "Provider returned error: m:free is temporarily rate-limited upstream", "429"},
		{"plain overflow", "400", quoted("prompt is too long"), fantasy.ErrContextOverflow, "Provider returned error: prompt is too long", "400"},
		{"html", "502", quoted("<html>bad gateway</html>"), fantasy.ErrTransient, "Provider returned error", "502"},
		{"empty", "400", `""`, fantasy.ErrInvalidRequest, "Provider returned error", "400"},
		{"null", "400", `null`, fantasy.ErrInvalidRequest, "Provider returned error", "400"},
	} {
		body := `{"error":{"message":"Provider returned error","code":` + c.code + `,"metadata":{"provider_name":"P","raw":` + c.raw + `}}}`
		status := map[string]int{"400": 400, "429": 429, "502": 502}[c.code]
		const start = `data: {"id":"g","model":"m","choices":[{"index":0,"delta":{"content":"hi"}}]}` + "\n\n"
		for how, rt := range map[string]cannedReply{
			"status":     {status, "application/json", body},
			"mid-stream": {200, "text/event-stream", start + "data: " + body + "\n\n"},
			"event":      {200, "text/event-stream", start + "event: error\ndata: " + body + "\n\n"},
			"reply":      {200, "application/json", body},
		} {
			cl := openrouter.New("k")
			cl.Transport.HTTP = &http.Client{Transport: rt}
			_, err := fantasy.Generate(t.Context(), cl, &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}})
			fe, ok := err.(*fantasy.Error)
			if !ok {
				t.Fatalf("%s, %s: %v", c.name, how, err)
			}
			if fe.Kind != c.kind || fe.Message != c.message || fe.Code != c.wire {
				t.Errorf("%s, %s: %v %q code %q; want %v %q %q", c.name, how, fe.Kind, fe.Message, fe.Code, c.kind, c.message, c.wire)
			}
		}
	}
}
