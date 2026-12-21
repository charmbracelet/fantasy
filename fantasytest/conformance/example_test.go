package conformance_test

import (
	"context"
	"iter"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/fantasytest/conformance"
	"charm.land/fantasy/v2/transport"
)

// localLLM stands in for a third-party Model: a client for one
// OpenAI-compatible server, written outside fantasy on top of its
// chatcompletions package, with a default model of its own.
type localLLM struct {
	c     *chatcompletions.Client
	model string
}

func newLocalLLM(baseURL, model, key string, rt http.RoundTripper) *localLLM {
	c := &chatcompletions.Client{Transport: transport.Client{BaseURL: baseURL, HTTP: &http.Client{Transport: rt}}}
	if key != "" {
		c.Transport.Auth = transport.Bearer(key)
	}
	return &localLLM{c: c, model: model}
}

func (m *localLLM) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	if req.Model == "" {
		r := *req
		r.Model = m.model
		req = &r
	}
	return m.c.Stream(ctx, req)
}

// localTarget describes localLLM serving qwen2.5:0.5b through Ollama.
// Its cassettes were recorded once against the server with
// FANTASY_RECORD=1 go test and are replayed by plain go test.
func localTarget() conformance.Target {
	return conformance.Target{
		Dir:   "../../testdata/cassettes/v2/ollama-qwen2.5-0.5b",
		API:   chatcompletions.API,
		Model: "qwen2.5:0.5b",
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			return newLocalLLM("http://127.0.0.1:11434/v1", "qwen2.5:0.5b", key, rt)
		},
		UnknownModel: conformance.UnknownModel{Model: "no-such-model", Kind: fantasy.ErrNotFound},
		Skip: map[string]string{
			conformance.ScenarioErrorAuth:     "Ollama has no auth",
			conformance.ScenarioCache:         "Ollama reports no cached tokens",
			conformance.ScenarioImage:         "text-only model",
			conformance.ScenarioMaxTokensTool: "Ollama sends no partial tool call when cut off",
		},
	}
}

// TestLocalLLMConformance is what a third-party module's test file holds.
func TestLocalLLMConformance(t *testing.T) {
	conformance.Conformance(t, localTarget())
}

// A third-party Model runs the conformance suite from a test function
// with a Target describing it; see TestLocalLLMConformance.
func ExampleConformance() {
	var t *testing.T // the test function's argument
	conformance.Conformance(t, localTarget())
}
