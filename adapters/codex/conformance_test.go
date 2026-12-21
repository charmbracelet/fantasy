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
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/fantasytest/conformance"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/internal/wirecheck"
)

// skipThinking: TestReasoningReplay covers encrypted reasoning replay
// with a prompt the model reasons over.
const skipThinking = "gpt-6-luna spends no reasoning tokens on 'What is 2 + 3?' at effort low (checked live)"

// TestConformance replays testdata/cassettes/v2/codex-*; record with
// go test -tags live -run Conformance ./adapters/codex. Recording reads
// FANTASY_OPENAI_OAUTH_ACCESS_TOKEN and FANTASY_OPENAI_OAUTH_ACCOUNT_ID;
// the recorder scrubs both headers and the user id the backend echoes.
func TestConformance(t *testing.T) {
	testenv.Live(t)
	account := "replay-account"
	if fantasytest.Recording() {
		account = testenv.Key(t, "FANTASY_OPENAI_OAUTH_ACCOUNT_ID")
	}
	conformance.Conformance(t, conformance.Target{
		Dir:   "../../testdata/cassettes/v2/codex-gpt-6-luna",
		API:   responses.API,
		Model: "gpt-6-luna",
		Key:   testenv.LiveKey(t, "FANTASY_OPENAI_OAUTH_ACCESS_TOKEN"),
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := codex.New(codex.Config{AccessToken: key, AccountID: account})
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel: conformance.UnknownModel{Model: "gpt-nope", Kind: fantasy.ErrNotFound}, // 400 model_not_found
		// Caching works but lags: back-to-back calls read nothing, a third
		// call 5 s later read 8320 of 8404 tokens (checked live).
		MinTokens:     16, // the API rejects max_output_tokens below 16
		ReportsCache:  false,
		CheckRequests: wirecheck.Default,
		Reasoning:     conformance.ReasoningSigned, // reasoning items go back by ID and encrypted content
		Skip: map[string]string{
			"thinking_tool":    skipThinking,
			"thinking_persist": skipThinking,
			"max_tokens":       "the API rejects max_output_tokens below 16",
			"stop_sequences":   "the Responses API has no stop sequences",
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
