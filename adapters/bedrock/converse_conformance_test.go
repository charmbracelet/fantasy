package bedrock_test

import (
	"net/http"
	"path/filepath"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/fantasytest/conformance"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/internal/wirecheck"
	"charm.land/fantasy/v2/transport"
)

// Why scenarios are skipped, shared across Converse targets.
const (
	skipCache    = "not recorded for Converse: TestConverseCache checks cachePoint placement and cache usage"
	skipThinking = "no signed reasoning to replay"
	skipImage    = "text-only model"
	skipNovaCut  = "Nova answers a tool call cut by maxTokens with a modelStreamErrorException, not stopReason max_tokens"
)

// converseTarget is a Converse conformance target; cassettes go to
// testdata/cassettes/v2/<name>.
func converseTarget(name, model string, skip map[string]string) conformance.Target {
	if skip == nil {
		skip = map[string]string{}
	}
	skip["cache"] = skipCache
	return conformance.Target{
		Dir:   "../../testdata/cassettes/v2/" + name,
		API:   converse.API,
		Model: model,
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := bedrock.NewConverse("us-east-1", transport.Bearer(key))
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:  conformance.UnknownModel{Model: "us.amazon.does-not-exist-v1:0", Kind: fantasy.ErrInvalidRequest}, // 400 ValidationException "The provided model identifier is invalid."
		CheckRequests: wirecheck.Default,
		Skip:          skip,
	}
}

// signed marks a target whose reasoning carries replayable signatures.
func signed(t conformance.Target) conformance.Target {
	t.Reasoning = conformance.ReasoningSigned
	return t
}

// TestConverseConformance replays testdata/cassettes/v2/converse-*; record
// with go test -tags live -run ConverseConformance ./adapters/bedrock.
func TestConverseConformance(t *testing.T) {
	testenv.Live(t)
	for _, tg := range []conformance.Target{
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
		tg.Key = testenv.LiveKey(t, "FANTASY_BEDROCK_API_KEY")
		t.Run(filepath.Base(tg.Dir), func(t *testing.T) { conformance.Conformance(t, tg) })
	}
}
