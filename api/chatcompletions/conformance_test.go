package chatcompletions_test

import (
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/providertest"
	"charm.land/fantasy/v2/transport"
)

const (
	omlxURL   = "http://127.0.0.1:18100/v1"
	ollamaURL = "http://127.0.0.1:11434/v1"
)

func local(baseURL string) func(key string, rt http.RoundTripper) fantasy.Model {
	return func(key string, rt http.RoundTripper) fantasy.Model {
		c := &chatcompletions.Client{Client: transport.Client{BaseURL: baseURL, HTTP: &http.Client{Transport: rt}}}
		if key != "" {
			c.Auth = transport.Bearer(key)
		}
		return c
	}
}

// TestConformance replays testdata/cassettes/v2/<target>; record against
// the local servers with go test -tags live -run Conformance ./api/chatcompletions.
func TestConformance(t *testing.T) {
	noAuth := "the server does not check keys on loopback"
	targets := []providertest.Target{
		{
			Name: "omlx-gpt-oss-20b", Model: "gpt-oss-20b-MXFP4-Q8",
			KeyEnv: "FANTASY_OMLX_API_KEY", New: local(omlxURL), ReportsCache: true,
			Reasoning: providertest.ReasoningText, MinTokens: 1024,
			UnknownModel: "no-such-model", UnknownModelKind: fantasy.ErrNotFound,
			Skip: map[string]string{"error_auth": noAuth, "image": "text-only model",
				"parallel_tools":  "gpt-oss makes one call per turn: add, then multiply, in two steps",
				"max_tokens_tool": "reasoning uses the whole 40-token budget before any call starts"},
		},
		{
			Name: "omlx-qwen4-35b", Model: "Qwen4-35B-A3B-MLX-4bit",
			KeyEnv: "FANTASY_OMLX_API_KEY", New: local(omlxURL), ReportsCache: true,
			Reasoning: providertest.ReasoningText, MinTokens: 2048,
			UnknownModel: "no-such-model", UnknownModelKind: fantasy.ErrNotFound,
			Skip: map[string]string{"error_auth": noAuth,
				"max_tokens_tool": "reasoning uses the whole 40-token budget before any call starts"},
		},
		{
			Name: "omlx-gemma-4-e2b", Model: "gemma-4-e2b-it-4bit",
			KeyEnv: "FANTASY_OMLX_API_KEY", New: local(omlxURL), ReportsCache: true,
			UnknownModel: "no-such-model", UnknownModelKind: fantasy.ErrNotFound,
			Skip: map[string]string{"error_auth": noAuth,
				"max_tokens_tool": "oMLX streams a cut-off gemma call as raw <|tool_call> text in content, never as tool_calls"},
		},
		{
			Name: "ollama-qwen2.5-0.5b", Model: "qwen2.5:0.5b", New: local(ollamaURL),
			UnknownModel: "no-such-model", UnknownModelKind: fantasy.ErrNotFound,
			Skip: map[string]string{"error_auth": "Ollama has no auth", "max_tokens_tool": "Ollama sends no partial tool call when cut off (finish length, no tool_calls), and qwen2.5:0.5b fits an abbreviated call in any larger budget", "cache": "Ollama reports no cached tokens", "image": "text-only model"},
		},
	}
	for _, tg := range targets {
		tg.API = chatcompletions.API
		t.Run(tg.Name, func(t *testing.T) {
			if !providertest.Recording() {
				t.Parallel()
			}
			providertest.Run(t, tg)
		})
	}
}
