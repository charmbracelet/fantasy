package bedrock_test

import (
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/providertest"
)

// TestConformanceChat replays testdata/cassettes/v2/bedrock-chat-*; record
// with go test -tags live -run ConformanceChat ./adapters/bedrock.
func TestConformanceChat(t *testing.T) {
	newChat := func(key string, rt http.RoundTripper) fantasy.Model {
		c := bedrock.NewChat("us-east-1", bedrock.APIKey(key))
		c.HTTP = &http.Client{Transport: rt}
		return c
	}
	targets := []providertest.Target{
		{
			Name: "bedrock-chat-gpt-oss-20b", Model: "openai.gpt-oss-20b-1:0",
			// Bedrock writes gpt-oss reasoning inline as <reasoning> text.
			New: func(key string, rt http.RoundTripper) fantasy.Model {
				c := newChat(key, rt).(*chatcompletions.Client)
				c.Options.ReasoningTags = &chatcompletions.Tags{Open: "<reasoning>", Close: "</reasoning>"}
				return c
			},
			Reasoning: providertest.ReasoningText, MinTokens: 1024,
			Skip: map[string]string{
				"image":             "text-only model",
				"parallel_tools":    "gpt-oss makes one call per turn: add, then multiply, in two steps",
				"max_tokens_tool":   "reasoning uses the whole 40-token budget before any call starts",
				"structured_output": "response_format is not enforced: the reply is '**Name{...}' after the reasoning",
				"stop_sequences":    "the server applies stop [\"7\"] inside the inline reasoning, so the answer comes back empty",
			},
		},
		{
			Name: "bedrock-chat-qwen3-32b", Model: "qwen.qwen3-32b-v1:0",
			// Returns no reasoning parts (checked live), so thinking scenarios skip.
			MinTokens: 1024,
			Skip:      map[string]string{"image": "text-only model"},
		},
	}
	for _, tg := range targets {
		tg.API = chatcompletions.API
		tg.KeyEnv = "FANTASY_BEDROCK_API_KEY"
		if tg.New == nil {
			tg.New = newChat
		}
		tg.UnknownModel, tg.UnknownModelKind = "openai.gpt-oss-nope-1:0", fantasy.ErrInvalidRequest
		tg.Skip["web_search"] = "no server-side web search on this endpoint"
		t.Run(tg.Name, func(t *testing.T) {
			if !providertest.Recording() {
				t.Parallel()
			}
			providertest.Run(t, tg)
		})
	}
}
