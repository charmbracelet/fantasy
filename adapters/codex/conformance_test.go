package codex_test

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/codex"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/internal/providertest"
	"charm.land/fantasy/v2/internal/testenv"
)

// skipThinking: TestReasoningReplay covers encrypted reasoning replay
// with a prompt the model reasons over.
const skipThinking = "gpt-6-luna spends no reasoning tokens on 'What is 2 + 3?' at effort low (checked live)"

// TestConformance replays testdata/cassettes/v2/codex-*; record with
// go test -tags live -run Conformance ./adapters/codex. Recording reads
// FANTASY_OPENAI_OAUTH_ACCESS_TOKEN and FANTASY_OPENAI_OAUTH_ACCOUNT_ID;
// the recorder scrubs both headers and the user id the backend echoes.
func TestConformance(t *testing.T) {
	account := "replay-account"
	if providertest.Recording() {
		account = testenv.Key(t, "FANTASY_OPENAI_OAUTH_ACCOUNT_ID")
	}
	providertest.Run(t, providertest.Target{
		Name:   "codex-gpt-6-luna",
		API:    responses.API,
		Model:  "gpt-6-luna",
		KeyEnv: "FANTASY_OPENAI_OAUTH_ACCESS_TOKEN",
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := codex.New(key, account)
			c.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:     "gpt-nope",
		UnknownModelKind: fantasy.ErrNotFound, // 400 model_not_found
		// Caching works but lags: back-to-back calls read nothing, a third
		// call 5 s later read 8320 of 8404 tokens (checked live).
		ReportsCache: false,
		Reasoning:    providertest.ReasoningSigned, // reasoning items carry their id in Signature
		Skip: map[string]string{
			"thinking_tool":    skipThinking,
			"thinking_persist": skipThinking,
			"max_tokens":       "the API rejects max_output_tokens below 16",
			"stop_sequences":   "the Responses API has no stop sequences",
			"web_search":       "the scenario checks Anthropic's server_tool_use blocks; TestCassettes covers web_search_call",
		},
	})
}

// TestCassettesScrubbed guards the recordings: the backend echoes the
// ChatGPT user id as safety_identifier, which cassette.Recorder redacts.
func TestCassettesScrubbed(t *testing.T) {
	userID := regexp.MustCompile(`user-[A-Za-z0-9]{16,}`)
	files, _ := filepath.Glob("../../testdata/cassettes/v2/codex*/*.json")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := userID.Find(b); m != nil {
			t.Errorf("%s holds a ChatGPT user id; check cassette.Recorder.Redact", f)
		}
	}
}
