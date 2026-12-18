//go:build live

package bedrock_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/transport"
)

// Run with: go test -tags live -run Live ./adapters/bedrock
// (FANTASY_BEDROCK_API_KEY in the environment or .env).

const liveModel = "us.anthropic.claude-haiku-4-5-20251001-v1:0"

func liveClient(t *testing.T) *messages.Client {
	t.Helper()
	c := bedrock.NewMessages("us-east-1", transport.Bearer(testenv.Key(t, "FANTASY_BEDROCK_API_KEY")))
	rec := &cassette.Recorder{}
	c.Transport.HTTP = &http.Client{Transport: rec}
	t.Cleanup(func() {
		if err := rec.Save("../../testdata/cassettes/v2/bedrock/" + t.Name() + ".json"); err != nil {
			t.Error(err)
		}
	})
	return c
}

func TestLiveText(t *testing.T) {
	c := liveClient(t)
	r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
		Model:     liveModel,
		MaxTokens: 64,
		Messages:  []fantasy.Message{fantasy.User("Reply with exactly the word: pineapple")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(r.Text()), "pineapple") || r.Usage.OutputTokens == 0 || r.Finish != fantasy.FinishStop {
		t.Fatalf("text %q finish %v usage %+v", r.Text(), r.Finish, r.Usage)
	}
}

// TestLiveGzipRejected is a canary: Bedrock InvokeModel does not accept
// Content-Encoding: gzip and answers 400 "malformed JSON" (not 415), so
// bedrock.New leaves compression off. If this starts passing a request,
// Bedrock gained support and compression can be turned on.
func TestLiveGzipRejected(t *testing.T) {
	c := liveClient(t)
	c.Transport.Compress = &transport.Gzip{}
	_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
		Model:     liveModel,
		MaxTokens: 64,
		System:    []fantasy.Part{fantasy.TextPart(strings.Repeat("You are a terse assistant. ", 200))},
		Messages:  []fantasy.Message{fantasy.User("Reply with exactly the word: mango")},
	})
	if fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Fatalf("Bedrock now handles gzip bodies (err %v); consider enabling compression", err)
	}
}

type addIn struct {
	A int `json:"a"`
	B int `json:"b"`
}

func TestLiveThinkingTools(t *testing.T) {
	c := liveClient(t)
	add := agent.NewTool("add", "Add two integers.", func(_ context.Context, in addIn) (string, error) {
		return strconv.Itoa(in.A + in.B), nil
	})
	a := &agent.Agent{
		Model: c,
		Request: fantasy.Request{
			Model:     liveModel,
			MaxTokens: 4096,
			Reasoning: &fantasy.ReasoningConfig{Budget: 1024},
			System:    []fantasy.Part{fantasy.TextPart("Use the add tool for arithmetic. Answer with just the number.")},
		},
		Tools: []agent.Tool{add},
	}
	s := &agent.State{Messages: []fantasy.Message{fantasy.User("What is 19 + 23?")}}
	ran := false
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := ev.(agent.ToolDone); ok && d.Call.Name == "add" {
			ran = true
		}
	}
	if got := s.Messages[len(s.Messages)-1].Text(); !ran || !strings.Contains(got, "42") {
		t.Fatalf("ran=%v answer %q", ran, got)
	}
}
