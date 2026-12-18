package bedrock_test

import (
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/internal/providertest"
)

// skipLunaThinking: TestResponsesReasoningReplay covers encrypted
// reasoning replay with a prompt the model does reason over.
const skipLunaThinking = "gpt-6 on Bedrock spends no reasoning tokens on 'What is 2 + 3?' at any effort (checked live)"

// TestConformanceResponses replays testdata/cassettes/v2/bedrock-responses-*;
// record with go test -tags live -run ConformanceResponses ./adapters/bedrock.
func TestConformanceResponses(t *testing.T) {
	providertest.Run(t, providertest.Target{
		Name:   "bedrock-responses-gpt-6-luna",
		API:    responses.API,
		Model:  "global.openai.gpt-6-luna",
		KeyEnv: "FANTASY_BEDROCK_API_KEY",
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := bedrock.NewResponses("us-east-1", bedrock.APIKey(key))
			c.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:     "global.openai.gpt-nope",
		UnknownModelKind: fantasy.ErrInvalidRequest,    // 400 "The provided model identifier is invalid."
		Reasoning:        providertest.ReasoningSigned, // reasoning items carry their id in Signature
		MinTokens:        1024,
		Skip: map[string]string{
			"thinking_tool":    skipLunaThinking,
			"thinking_persist": skipLunaThinking,
			"max_tokens":       "the API rejects max_output_tokens below 16",
			"stop_sequences":   "the Responses API has no stop sequences",
			"web_search":       "the scenario checks Anthropic's server_tool_use blocks; TestCassettes covers web_search_call",
		},
	})
}
