package fantasytest_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"iter"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/fantasytest"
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
func localTarget() fantasytest.Target {
	return fantasytest.Target{
		Dir:   "../testdata/cassettes/v2/ollama-qwen2.5-0.5b",
		API:   chatcompletions.API,
		Model: "qwen2.5:0.5b",
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			return newLocalLLM("http://127.0.0.1:11434/v1", "qwen2.5:0.5b", key, rt)
		},
		UnknownModel: fantasytest.UnknownModel{Model: "no-such-model", Kind: fantasy.ErrNotFound},
		Skip: map[string]string{
			fantasytest.ScenarioErrorAuth:     "Ollama has no auth",
			fantasytest.ScenarioCache:         "Ollama reports no cached tokens",
			fantasytest.ScenarioImage:         "text-only model",
			fantasytest.ScenarioMaxTokensTool: "Ollama sends no partial tool call when cut off",
		},
	}
}

// TestLocalLLMConformance is what a third-party module's test file holds.
func TestLocalLLMConformance(t *testing.T) {
	fantasytest.Conformance(t, localTarget())
}

// A third-party Model runs the conformance suite from a test function
// with a Target describing it; see TestLocalLLMConformance.
func ExampleConformance() {
	var t *testing.T // the test function's argument
	fantasytest.Conformance(t, localTarget())
}

// Code that drives a model is tested against a Fake: script the replies,
// run the code, then inspect what it sent.
func ExampleFake() {
	f := &fantasytest.Fake{Turns: []fantasytest.Turn{
		{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "c1", Name: "weather", Input: jsontext.Value(`{"city":"Florence"}`)})}},
		{Parts: []fantasy.Part{fantasy.TextPart("40 C and sunny.")}, Usage: fantasy.Usage{InputTokens: 20, OutputTokens: 5}},
	}}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("Weather in Florence?")}}

	r, _ := fantasy.Generate(context.Background(), f, req)
	fmt.Println(r.Finish, r.Message.ToolCalls()[0].Name)
	req.Messages = append(req.Messages, r.Message)
	r, _ = fantasy.Generate(context.Background(), f, req)
	fmt.Println(r.Finish, r.Text(), r.Usage.OutputTokens)
	fmt.Println(len(f.Requests()), "requests; the second has", len(f.Requests()[1].Messages), "messages")
	// Output:
	// tool_calls weather
	// stop 40 C and sunny. 5
	// 2 requests; the second has 2 messages
}

// Check wraps any Model so a test fails when its streams break the
// contract on fantasy.Model.
func ExampleCheck() {
	var t *testing.T // the test function's argument
	m := fantasytest.Check(t, chatcompletions.API, newLocalLLM("http://127.0.0.1:11434/v1", "qwen2.5:0.5b", "", nil))
	_, _ = fantasy.Generate(t.Context(), m, &fantasy.Request{Messages: []fantasy.Message{fantasy.User("hi")}})
}

// Tests outside the conformance suite record and replay their own
// cassettes. Record and Replay get the same options, so the requests the
// client sends are redacted the way the cassette was.
func ExampleReplay() {
	var t *testing.T // the test function's argument
	const path = "testdata/weather.json"
	opts := []fantasytest.Option{fantasytest.Redact("user_id"), fantasytest.IgnoreHeaders("X-Request-Id")}
	var rt http.RoundTripper
	if fantasytest.Recording() {
		rt = fantasytest.Record(t, path, nil, opts...)
	} else {
		rt = fantasytest.Replay(t, path, opts...)
	}
	m := newLocalLLM("http://127.0.0.1:11434/v1", "qwen2.5:0.5b", "", rt)
	_, _ = fantasy.Generate(t.Context(), m, &fantasy.Request{Messages: []fantasy.Message{fantasy.User("hi")}})
}
