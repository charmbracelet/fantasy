package bedrock_test

import (
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/internal/providertest"
)

// Why scenarios are skipped, shared across Converse targets.
const (
	skipCache     = "the scenario reads Anthropic cache_control; Converse cachePoint blocks are checked by TestConverseCache"
	skipThinking  = "no signed reasoning to replay"
	skipImage     = "text-only model"
	skipWebSearch = "Converse has no server-side web search"
	skipNovaCut   = "Nova answers a tool call cut by maxTokens with a modelStreamErrorException, not stopReason max_tokens"
)

// converseTarget is a Converse conformance target; cassettes go to
// testdata/cassettes/v2/<name>.
func converseTarget(name, model string, skip map[string]string) providertest.Target {
	if skip == nil {
		skip = map[string]string{}
	}
	skip["cache"] = skipCache
	skip["web_search"] = skipWebSearch
	return providertest.Target{
		Name:   name,
		API:    converse.API,
		Model:  model,
		KeyEnv: "FANTASY_BEDROCK_API_KEY",
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := bedrock.NewConverse("us-east-1", bedrock.APIKey(key))
			c.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:     "us.amazon.does-not-exist-v1:0",
		UnknownModelKind: fantasy.ErrInvalidRequest, // 400 ValidationException "The provided model identifier is invalid."
		Skip:             skip,
	}
}

// signed marks a target whose reasoning carries replayable signatures.
func signed(t providertest.Target) providertest.Target {
	t.Reasoning = providertest.ReasoningSigned
	return t
}

// TestConverseConformance replays testdata/cassettes/v2/converse-*; record
// with go test -tags live -run ConverseConformance ./adapters/bedrock.
func TestConverseConformance(t *testing.T) {
	for _, tg := range []providertest.Target{
		signed(converseTarget("converse-claude-haiku-4-5", "us.anthropic.claude-haiku-4-5-20251001-v1:0", nil)),
		converseTarget("converse-nova-micro", "us.amazon.nova-micro-v1:0", map[string]string{
			"thinking_tool": skipThinking, "thinking_persist": skipThinking, "image": skipImage,
			"max_tokens_tool": skipNovaCut,
			"stop_sequences":  "Nova includes the stop sequence in the returned text",
		}),
		converseTarget("converse-ministral-3-8b", "mistral.ministral-3-8b-instruct", map[string]string{
			"thinking_tool": skipThinking, "thinking_persist": skipThinking,
			"stop_sequences":    "400: This model doesn't support the stopSequences field",
			"structured_output": "the schema is honored but the 8B model invents its own name for Alice",
		}),
		converseTarget("converse-deepseek-v3-2", "deepseek.v3.2", map[string]string{
			"thinking_tool": skipThinking, "thinking_persist": skipThinking, "image": skipImage,
			"stop_sequences":    "400: This model doesn't support the stopSequences field",
			"structured_output": "the schema is honored but the model invents a surname for Alice",
		}),
	} {
		t.Run(tg.Name, func(t *testing.T) { providertest.Run(t, tg) })
	}
}
