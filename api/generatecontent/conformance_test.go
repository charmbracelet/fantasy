package generatecontent_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/fantasytest/conformance"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/internal/wirecheck"
)

// TestConformance replays testdata/cassettes/v2/gemini; record with
// go test -tags live -run Conformance ./api/generatecontent.
func TestConformance(t *testing.T) {
	testenv.Live(t)
	conformance.Conformance(t, conformance.Target{
		Dir:   "../../testdata/cassettes/v2/gemini",
		API:   generatecontent.API,
		Model: "gemini-3.1-flash-lite",
		Key:   testenv.LiveKey(t, "FANTASY_GEMINI_API_KEY"),
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := generatecontent.New(key)
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:  conformance.UnknownModel{Model: "gemini-does-not-exist-1", Kind: fantasy.ErrNotFound},
		CheckRequests: wirecheck.Default,
		Reasoning:     conformance.ReasoningSignedBinary,
		MinTokens:     1024, // thoughts count against maxOutputTokens
		Skip: map[string]string{
			// Recorded live: maxOutputTokens 40 answers MAX_TOKENS with only an
			// empty signed text part; Gemini drops a cut-off call entirely.
			"max_tokens_tool": "Gemini sends no partial function call when cut off",
		},
	})
}

// TestNoKeyInCassettes checks recordings for the Gemini key itself: its
// current format matches no pattern TestNoSecrets knows. It never prints
// the key.
func TestNoKeyInCassettes(t *testing.T) {
	key := testenv.Key(t, "FANTASY_GEMINI_API_KEY")
	files, _ := filepath.Glob("../../testdata/cassettes/v2/gemini/*.json")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(key)) {
			t.Errorf("%s contains the API key", f)
		}
	}
}
