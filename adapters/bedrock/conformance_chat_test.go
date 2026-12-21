package bedrock_test

import (
	"net/http"
	"path/filepath"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/fantasytest/conformance"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/internal/wirecheck"
	"charm.land/fantasy/v2/transport"
)

// TestConformanceChat replays testdata/cassettes/v2/bedrock-chat-*; record
// with go test -tags live -run ConformanceChat ./adapters/bedrock.
func TestConformanceChat(t *testing.T) {
	testenv.Live(t)
	newChat := func(key string, rt http.RoundTripper) fantasy.Model {
		c := bedrock.NewChatCompletions("us-east-1", transport.Bearer(key))
		c.Transport.HTTP = &http.Client{Transport: rt}
		return c
	}
	targets := []conformance.Target{
		{
			Dir: "../../testdata/cassettes/v2/bedrock-chat-gpt-oss-20b", Model: "openai.gpt-oss-20b-1:0",
			// Bedrock writes gpt-oss reasoning inline as <reasoning> text.
			New: func(key string, rt http.RoundTripper) fantasy.Model {
				c := newChat(key, rt).(*chatcompletions.Client)
				c.Options.ReasoningTags = &chatcompletions.Tags{Open: "<reasoning>", Close: "</reasoning>"}
				return c
			},
			Reasoning: conformance.ReasoningText, MinTokens: 1024,
			Skip: map[string]string{
				"image":             "text-only model",
				"parallel_tools":    "gpt-oss makes one call per turn: add, then multiply, in two steps",
				"max_tokens_tool":   "reasoning uses the whole 40-token budget before any call starts",
				"structured_output": "response_format is not enforced: the reply is '**Name{...}' after the reasoning",
				"stop_sequences":    "the server applies stop [\"7\"] inside the inline reasoning, so the answer comes back empty",
			},
		},
		{
			Dir: "../../testdata/cassettes/v2/bedrock-chat-qwen3-32b", Model: "qwen.qwen3-32b-v1:0",
			// Returns no reasoning parts (checked live), so thinking scenarios skip.
			MinTokens: 1024,
			Skip:      map[string]string{"image": "text-only model"},
		},
	}
	for _, tg := range targets {
		tg.API = chatcompletions.API
		tg.CheckRequests = wirecheck.Default
		tg.Key = testenv.LiveKey(t, "FANTASY_BEDROCK_API_KEY")
		if tg.New == nil {
			tg.New = newChat
		}
		tg.UnknownModel = conformance.UnknownModel{Model: "openai.gpt-oss-nope-1:0", Kind: fantasy.ErrInvalidRequest}
		t.Run(filepath.Base(tg.Dir), func(t *testing.T) {
			if !fantasytest.Recording() {
				t.Parallel()
			}
			conformance.Conformance(t, tg)
		})
	}
}
