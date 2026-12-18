package messages_test

import (
	"encoding/json/jsontext"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/providertest"
)

// TestConformance replays testdata/cassettes/v2/anthropic; record with
// go test -tags live -run Conformance ./api/messages.
func TestConformance(t *testing.T) {
	providertest.Run(t, providertest.Target{
		Name:   "anthropic",
		API:    messages.API,
		Model:  "claude-haiku-4-5-20251001",
		KeyEnv: "FANTASY_ANTHROPIC_API_KEY",
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := messages.New(key)
			c.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:     "claude-does-not-exist-1",
		UnknownModelKind: fantasy.ErrNotFound, // 404 not_found_error
		ReportsCache:     true,
		ExplicitCache:    true,
		Reasoning:        providertest.ReasoningSigned,
		WebSearch: []fantasy.Option{&messages.Options{Tools: []messages.Tool{{
			Type: "web_search_20250305", Name: "web_search",
			Extra: map[string]jsontext.Value{"max_uses": jsontext.Value("1")},
		}}}},
	})
}
