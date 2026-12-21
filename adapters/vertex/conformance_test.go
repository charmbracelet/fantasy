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
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/fantasytest/conformance"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/internal/wirecheck"
	"charm.land/fantasy/v2/transport"
)

// Recording needs FANTASY_VERTEX_TOKEN=$(gcloud auth print-access-token)
// and optionally VERTEXAI_PROJECT; replay always uses the recorded project,
// so the URLs match the cassettes whatever the environment says.
const tokenEnv = "FANTASY_VERTEX_TOKEN"

const recordedProject = "fantasy-playground-472418"

func project() string {
	if fantasytest.Recording() {
		return cmp.Or(os.Getenv("VERTEXAI_PROJECT"), recordedProject)
	}
	return recordedProject
}

// static authorizes with a fixed token.
func static(key string) transport.Authorizer {
	return vertex.TokenAuth(func(context.Context) (string, error) { return key, nil })
}

// TestConformanceGemini replays testdata/cassettes/v2/vertex-gemini; record
// with go test -tags live -run Conformance ./adapters/vertex.
func TestConformanceGemini(t *testing.T) {
	testenv.Live(t)
	conformance.Conformance(t, conformance.Target{
		Dir:   "../../testdata/cassettes/v2/vertex-gemini",
		API:   generatecontent.API,
		Model: "gemini-3.1-flash-lite",
		Key:   testenv.LiveKey(t, tokenEnv),
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := vertex.NewGenerateContent(project(), "global", static(key))
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:  conformance.UnknownModel{Model: "gemini-does-not-exist-1", Kind: fantasy.ErrNotFound},
		CheckRequests: wirecheck.Default,
		Reasoning:     conformance.ReasoningSignedBinary,
		MinTokens:     1024,
		Skip: map[string]string{
			"max_tokens_tool": "Gemini sends no partial function call when cut off",
		},
	})
}

// TestConformanceExpress records testdata/cassettes/v2/vertex-gemini-express
// with a Vertex express-mode key in FANTASY_VERTEX_API_KEY. It is live-only
// until a key Vertex accepts exists and cassettes are committed.
func TestConformanceExpress(t *testing.T) {
	testenv.Live(t)
	if !fantasytest.Recording() {
		t.Skip("live only: no vertex-gemini-express cassettes yet; record with -tags live and a Vertex express key in FANTASY_VERTEX_API_KEY")
	}
	conformance.Conformance(t, conformance.Target{
		Dir:   "../../testdata/cassettes/v2/vertex-gemini-express",
		API:   generatecontent.API,
		Model: "gemini-3.1-flash-lite",
		Key:   testenv.LiveKey(t, "FANTASY_VERTEX_API_KEY"),
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := vertex.NewGenerateContentExpress(key)
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:  conformance.UnknownModel{Model: "gemini-does-not-exist-1", Kind: fantasy.ErrNotFound},
		CheckRequests: wirecheck.Default,
		Reasoning:     conformance.ReasoningSignedBinary,
		MinTokens:     1024,
		Skip: map[string]string{
			"max_tokens_tool": "Gemini sends no partial function call when cut off",
		},
	})
}

// TestConformanceAnthropic replays testdata/cassettes/v2/vertex-anthropic.
// structured_output skips on the recorded 400: the project's org policy
// (vertexai.allowedPartnerModelFeatures) disallows structured_outputs.
func TestConformanceAnthropic(t *testing.T) {
	testenv.Live(t)
	conformance.Conformance(t, conformance.Target{
		Dir:   "../../testdata/cassettes/v2/vertex-anthropic",
		API:   messages.API,
		Model: "claude-haiku-4-5@20251001",
		Key:   testenv.LiveKey(t, tokenEnv),
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := vertex.NewMessages(project(), "global", static(key))
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:  conformance.UnknownModel{Model: "claude-does-not-exist-1", Kind: fantasy.ErrNotFound},
		ReportsCache:  true,
		CheckRequests: wirecheck.Anthropic,
		Reasoning:     conformance.ReasoningSigned,
	})
}
