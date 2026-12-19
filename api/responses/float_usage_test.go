package responses

import "testing"

// Proxies in front of the Responses API sometimes send counts as 10.0.
func TestStreamFloatUsage(t *testing.T) {
	done := `{"type":"response.completed","response":{"id":"r","model":"m","status":"completed","usage":{"input_tokens":10.0,"input_tokens_details":{"cached_tokens":4e0},"output_tokens":7.00,"output_tokens_details":{"reasoning_tokens":3.0}}}}`
	r, _, err := run(t, sseBody(evCreated, done))
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage.InputTokens != 10 || r.Usage.CacheReadTokens != 4 || r.Usage.OutputTokens != 7 || r.Usage.ReasoningTokens != 3 {
		t.Fatalf("usage %+v", r.Usage)
	}
}
