package messages

import (
	"testing"

	"charm.land/fantasy/v2"
)

// Some Anthropic-compatible proxies send token counts as 10.0; the stream
// must not fail on them.
func TestStreamFloatUsage(t *testing.T) {
	start := `{"type":"message_start","message":{"id":"m","model":"x","usage":{"input_tokens":10.0,"cache_read_input_tokens":1e1,"output_tokens":1}}}`
	delta := `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2.0e0}}`
	f := &fake{body: sseBody(start, delta, evStop)}
	r, err := fantasy.Generate(t.Context(), client(f), &fantasy.Request{Model: "x", MaxTokens: 5, Messages: []fantasy.Message{fantasy.User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage.InputTokens != 20 || r.Usage.CacheReadTokens != 10 || r.Usage.OutputTokens != 2 {
		t.Fatalf("usage %+v", r.Usage)
	}
}
