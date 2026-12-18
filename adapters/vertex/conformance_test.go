package vertex_test

import (
	"cmp"
	"context"
	"net/http"
	"os"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/vertex"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/providertest"
	"charm.land/fantasy/v2/transport"
)

// Recording needs FANTASY_VERTEX_TOKEN=$(gcloud auth print-access-token)
// and VERTEXAI_PROJECT; replay uses the project in the cassette URLs.
const tokenEnv = "FANTASY_VERTEX_TOKEN"

func project() string { return cmp.Or(os.Getenv("VERTEXAI_PROJECT"), "fantasy-playground-472418") }

// static authorizes with a fixed token.
func static(key string) transport.Authorizer {
	return vertex.TokenAuth(func(context.Context) (string, error) { return key, nil })
}

// TestConformanceGemini replays testdata/cassettes/v2/vertex-gemini; record
// with go test -tags live -run Conformance ./adapters/vertex.
func TestConformanceGemini(t *testing.T) {
	providertest.Run(t, providertest.Target{
		Name:   "vertex-gemini",
		API:    generatecontent.API,
		Model:  "gemini-3.1-flash-lite",
		KeyEnv: tokenEnv,
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := vertex.NewGemini(project(), "global", static(key))
			c.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:     "gemini-does-not-exist-1",
		UnknownModelKind: fantasy.ErrNotFound,
		Reasoning:        providertest.ReasoningSignedBinary,
		MinTokens:        1024,
		Skip: map[string]string{
			"web_search":      "googleSearch grounding returns metadata, not replayable parts",
			"max_tokens_tool": "Gemini sends no partial function call when cut off",
		},
	})
}

// TestConformanceExpress records testdata/cassettes/v2/vertex-gemini-express
// with a Vertex express-mode key in FANTASY_VERTEX_API_KEY. It is live-only
// until a key Vertex accepts exists and cassettes are committed.
func TestConformanceExpress(t *testing.T) {
	if !providertest.Recording() {
		t.Skip("live only: no vertex-gemini-express cassettes yet; record with -tags live and a Vertex express key in FANTASY_VERTEX_API_KEY")
	}
	providertest.Run(t, providertest.Target{
		Name:   "vertex-gemini-express",
		API:    generatecontent.API,
		Model:  "gemini-3.1-flash-lite",
		KeyEnv: "FANTASY_VERTEX_API_KEY",
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := vertex.NewGeminiExpress(key)
			c.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:     "gemini-does-not-exist-1",
		UnknownModelKind: fantasy.ErrNotFound,
		Reasoning:        providertest.ReasoningSignedBinary,
		MinTokens:        1024,
		Skip: map[string]string{
			"web_search":      "googleSearch grounding returns metadata, not replayable parts",
			"max_tokens_tool": "Gemini sends no partial function call when cut off",
		},
	})
}

// TestConformanceAnthropic replays testdata/cassettes/v2/vertex-anthropic.
func TestConformanceAnthropic(t *testing.T) {
	providertest.Run(t, providertest.Target{
		Name:   "vertex-anthropic",
		API:    messages.API,
		Model:  "claude-haiku-4-5@20251001",
		KeyEnv: tokenEnv,
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := vertex.NewAnthropic(project(), "global", static(key))
			c.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:     "claude-does-not-exist-1",
		UnknownModelKind: fantasy.ErrNotFound,
		ReportsCache:     true,
		ExplicitCache:    true,
		Reasoning:        providertest.ReasoningSigned,
		Skip:             map[string]string{"web_search": "not verified on Vertex"},
	})
}
