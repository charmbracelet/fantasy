//go:build live

package awsauth_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/adapters/bedrock/awsauth"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/transport"
)

// Run with: go test -tags live -run Live ./... (needs AWS credentials,
// e.g. AWS_PROFILE with a fresh `aws sso login`).

const liveModel = "us.anthropic.claude-haiku-4-5-20251001-v1:0"

func liveClient(t *testing.T) (*messages.Client, *awsauth.Auth) {
	t.Helper()
	auth, err := awsauth.Default(t.Context(), awsauth.Config{Region: "us-east-1"})
	if err != nil {
		t.Skipf("no AWS credentials: %v", err)
	}
	probe, _ := http.NewRequest(http.MethodPost, bedrock.BaseURL(auth.Region), nil)
	if err := auth.Authorize(t.Context(), probe, nil); err != nil {
		t.Skipf("AWS credentials unusable: %v", err)
	}
	c := bedrock.NewMessages(auth.Region, auth)
	rec := &cassette.Recorder{}
	c.Transport.HTTP = &http.Client{Transport: rec}
	t.Cleanup(func() {
		if err := rec.Save("../../../testdata/cassettes/v2/bedrock/" + t.Name() + ".json"); err != nil {
			t.Error(err)
		}
	})
	return c, auth
}

func TestLiveSigV4Text(t *testing.T) {
	c, _ := liveClient(t)
	r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
		Model:     liveModel,
		MaxTokens: 64,
		Messages:  []fantasy.Message{fantasy.User("Reply with exactly the word: pineapple")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(r.Text()), "pineapple") || r.Usage.OutputTokens == 0 {
		t.Fatalf("text %q usage %+v", r.Text(), r.Usage)
	}
}

type addIn struct {
	A int `json:"a"`
	B int `json:"b"`
}

func TestLiveSigV4ThinkingTools(t *testing.T) {
	c, _ := liveClient(t)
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
	for _, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := s.Messages[len(s.Messages)-1].Text(); !strings.Contains(got, "42") {
		t.Fatalf("answer %q", got)
	}
}

func TestLiveBadAPIKey(t *testing.T) {
	c := bedrock.NewMessages("us-east-1", transport.Bearer("not-a-real-key"))
	_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
		Model: liveModel, MaxTokens: 8, Messages: []fantasy.Message{fantasy.User("hi")},
	})
	if fantasy.KindOf(err) != fantasy.ErrAuth {
		t.Fatalf("got %v (%v)", fantasy.KindOf(err), err)
	}
}
