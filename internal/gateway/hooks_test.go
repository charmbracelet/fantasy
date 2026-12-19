package gateway

import (
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
)

// TestCacheControl rounds a hint's TTL up to the API's offers, as
// api/messages does: ten minutes is the hour, not the default five.
func TestCacheControl(t *testing.T) {
	for _, c := range []struct {
		ttl  time.Duration
		want string
	}{
		{0, `{"type":"ephemeral"}`},
		{time.Minute, `{"type":"ephemeral","ttl":"5m"}`},
		{5 * time.Minute, `{"type":"ephemeral","ttl":"5m"}`},
		{6 * time.Minute, `{"type":"ephemeral","ttl":"1h"}`},
		{10 * time.Minute, `{"type":"ephemeral","ttl":"1h"}`},
		{time.Hour, `{"type":"ephemeral","ttl":"1h"}`},
	} {
		if got := CacheControl(&fantasy.CacheHint{TTL: c.ttl}); string(got) != c.want {
			t.Errorf("CacheControl(TTL %v) = %s, want %s", c.ttl, got, c.want)
		}
	}
}

// TestProducer: ":" and "#" are Producer delimiters, so a format cannot
// carry them into one, and the result reads back with FormatOf.
func TestProducer(t *testing.T) {
	if got, want := Producer("vercel", FormatOpenAI, "openai/gpt-5"), fantasy.ProducerOf("vercel/"+FormatOpenAI, "openai/gpt-5"); got != want {
		t.Errorf("Producer = %q, want %q", got, want)
	}
	if got := Producer("openrouter", "a:b#c", "m"); got != fantasy.ProducerOf("openrouter/a_b_c", "m") {
		t.Errorf("Producer of a delimiting format = %q", got)
	}
	if _, ok := FormatOf("openrouter", "m", Producer("openrouter", "a:b", "m")); !ok {
		t.Errorf("a Producer made from a delimiting format does not read back")
	}
}

// TestApplyReasoning: a gateway's own Reasoning wins over the fantasy
// request's, and neither sends nothing.
func TestApplyReasoning(t *testing.T) {
	w := &chatcompletions.Request{ReasoningEffort: "high"}
	ApplyReasoning(w, nil, nil)
	if w.ReasoningEffort != "high" || len(w.Extra) != 0 {
		t.Errorf("no reasoning asked, sent %+v", w)
	}
	ApplyReasoning(w, nil, &fantasy.ReasoningConfig{Budget: 99})
	if string(w.Extra["reasoning"]) != `{"max_tokens":99}` || w.ReasoningEffort != "" {
		t.Errorf("budget: %+v", w)
	}
	on := false
	ApplyReasoning(w, &Reasoning{Enabled: &on}, &fantasy.ReasoningConfig{Budget: 99})
	if string(w.Extra["reasoning"]) != `{"max_tokens":99}` {
		t.Errorf("Request.Extra keeps the first reasoning object: %s", w.Extra["reasoning"])
	}
	w = &chatcompletions.Request{}
	ApplyReasoning(w, &Reasoning{Enabled: &on}, nil)
	if string(w.Extra["reasoning"]) != `{"enabled":false}` {
		t.Errorf("own Reasoning: %s", w.Extra["reasoning"])
	}
}
