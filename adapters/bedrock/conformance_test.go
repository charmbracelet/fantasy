package bedrock_test

import (
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/fantasytest/conformance"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/internal/wirecheck"
	"charm.land/fantasy/v2/transport"
)

// TestConformance replays testdata/cassettes/v2/bedrock; record with
// go test -tags live -run Conformance ./adapters/bedrock.
func TestConformance(t *testing.T) {
	testenv.Live(t)
	conformance.Conformance(t, conformance.Target{
		Dir:   "../../testdata/cassettes/v2/bedrock",
		API:   messages.API,
		Model: "us.anthropic.claude-haiku-4-5-20251001-v1:0",
		Key:   testenv.LiveKey(t, "FANTASY_BEDROCK_API_KEY"),
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := bedrock.NewMessages("us-east-1", transport.Bearer(key))
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:  conformance.UnknownModel{Model: "us.anthropic.claude-does-not-exist-v1:0", Kind: fantasy.ErrInvalidRequest}, // 400 ValidationException "The provided model identifier is invalid."
		ReportsCache:  true,
		CheckRequests: wirecheck.Anthropic,
		Reasoning:     conformance.ReasoningSigned,
	})
}
