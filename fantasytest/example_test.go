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

// localLLM is a Model a third party might write: a client for one
// OpenAI-compatible server, over the chatcompletions package.
type localLLM struct {
	*chatcompletions.Client
	model string
}

// newLocalLLM stands in for a third-party Model, built on the
// chatcompletions package, with a default model of its own.
func newLocalLLM(baseURL, key string, rt http.RoundTripper) *localLLM {
	c := &chatcompletions.Client{Transport: transport.Client{BaseURL: baseURL, HTTP: &http.Client{Transport: rt}}}
	if key != "" {
		c.Transport.Auth = transport.Bearer(key)
	}
	return &localLLM{Client: c, model: "qwen2.5:0.5b"}
}

func (m *localLLM) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	if req.Model == "" {
		r := *req
		r.Model = m.model
		req = &r
	}
	return m.Client.Stream(ctx, req)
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

// A test model of your own plays a Turn's contract-valid stream with Seq,
// here one that records the request and fails the call if the context is
// already done.
func ExampleTurn_Seq() {
	m := fantasy.ModelFunc(func(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		turn := fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart("hello from " + req.Model)}, Usage: fantasy.Usage{InputTokens: 1, OutputTokens: 2}}
		return turn.Seq(ctx, "my-api", req.Model, 0)
	})
	r, _ := fantasy.Generate(context.Background(), m, &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}})
	fmt.Println(r.Text(), r.Info.ID, r.Usage.OutputTokens)
	// Output:
	// hello from m fake-1 2
}

// Check wraps any Model so a test fails when its streams break the
// contract on fantasy.Model.
func ExampleCheck() {
	var t *testing.T // the test function's argument
	m := fantasytest.Check(t, chatcompletions.API, newLocalLLM("http://127.0.0.1:11434/v1", "", nil))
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
	m := newLocalLLM("http://127.0.0.1:11434/v1", "", rt)
	_, _ = fantasy.Generate(t.Context(), m, &fantasy.Request{Messages: []fantasy.Message{fantasy.User("hi")}})
}
