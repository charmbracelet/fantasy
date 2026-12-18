//go:build live

package messages_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/testenv"
)

// Run with: go test -tags live -run Live ./api/messages
// Recordings land in testdata/cassettes/v2/messages, with credentials
// removed, for offline replay.

const liveModel = "claude-haiku-4-5-20251001"

func liveClient(t *testing.T) *messages.Client {
	t.Helper()
	c := messages.New(testenv.Key(t, "FANTASY_ANTHROPIC_API_KEY"))
	rec := &cassette.Recorder{}
	c.Transport.HTTP = &http.Client{Transport: rec}
	t.Cleanup(func() {
		if err := rec.Save("../../testdata/cassettes/v2/messages/" + t.Name() + ".json"); err != nil {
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
	if !strings.Contains(strings.ToLower(r.Text()), "pineapple") || r.Finish != fantasy.FinishStop {
		t.Fatalf("text %q finish %v", r.Text(), r.Finish)
	}
	if r.Usage.InputTokens == 0 || r.Usage.OutputTokens == 0 || r.Info.ID == "" || r.Info.Model == "" {
		t.Fatalf("usage %+v info %+v", r.Usage, r.Info)
	}
}

type addIn struct {
	A int `json:"a" description:"first number"`
	B int `json:"b" description:"second number"`
}

// TestLiveThinkingToolReplay runs a thinking model through a tool call, so
// the signed thinking block is replayed on the second step, then saves and
// reloads the state and asks a follow-up that replays it again.
func TestLiveThinkingToolReplay(t *testing.T) {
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
	s := &agent.State{Messages: []fantasy.Message{fantasy.User("What is 2 + 3?")}}
	var ran bool
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := ev.(agent.ToolDone); ok && d.Call.Name == "add" {
			ran = true
		}
	}
	last := s.Messages[len(s.Messages)-1]
	if !ran || !strings.Contains(last.Text(), "5") {
		t.Fatalf("ran=%v last=%q", ran, last.Text())
	}
	signed := false
	for _, m := range s.Messages {
		for _, p := range m.Parts {
			if p.Kind == fantasy.PartReasoning && len(p.Reasoning.Signature) > 0 {
				signed = true
			}
		}
	}
	if !signed {
		t.Fatal("no signed reasoning in history")
	}

	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded agent.State
	if err := json.Unmarshal(b, &reloaded); err != nil {
		t.Fatal(err)
	}
	reloaded.Messages = append(reloaded.Messages, fantasy.User("Now add 10 to that."))
	for _, err := range a.Run(t.Context(), &reloaded) {
		if err != nil {
			t.Fatalf("replaying signed thinking after a JSON round trip: %v", err)
		}
	}
	if got := reloaded.Messages[len(reloaded.Messages)-1].Text(); !strings.Contains(got, "15") {
		t.Fatalf("follow-up %q", got)
	}
}

func TestLiveAuthError(t *testing.T) {
	testenv.Key(t, "FANTASY_ANTHROPIC_API_KEY") // only run alongside the other live tests
	c := messages.New("sk-ant-invalid")
	rec := &cassette.Recorder{}
	c.Transport.HTTP = &http.Client{Transport: rec}
	_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
		Model: liveModel, MaxTokens: 8, Messages: []fantasy.Message{fantasy.User("hi")},
	})
	if fantasy.KindOf(err) != fantasy.ErrAuth {
		t.Fatalf("got %v (%v)", fantasy.KindOf(err), err)
	}
	if err := rec.Save("../../testdata/cassettes/v2/messages/" + t.Name() + ".json"); err != nil {
		t.Fatal(err)
	}
}
