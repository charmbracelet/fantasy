package bedrock_test

import (
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/providertest"
)

// TestConformance replays testdata/cassettes/v2/bedrock; record with
// go test -tags live -run Conformance ./adapters/bedrock.
func TestConformance(t *testing.T) {
	providertest.Run(t, providertest.Target{
		Name:   "bedrock",
		API:    messages.API,
		Model:  "us.anthropic.claude-haiku-4-5-20251001-v1:0",
		KeyEnv: "FANTASY_BEDROCK_API_KEY",
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := bedrock.New("us-east-1", bedrock.APIKey(key))
			c.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:     "us.anthropic.claude-does-not-exist-v1:0",
		UnknownModelKind: fantasy.ErrInvalidRequest, // 400 ValidationException "The provided model identifier is invalid."
		ReportsCache:     true,
		ExplicitCache:    true,
		Reasoning:        providertest.ReasoningSigned,
		Skip:             map[string]string{"web_search": "Bedrock has no server-side web search"},
	})
}
