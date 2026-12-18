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
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/transport"
)

var chatModels = []string{"openai.gpt-oss-20b-1:0", "qwen.qwen3-32b-v1:0"}

func liveChat(t *testing.T, key string) *chatcompletions.Client {
	t.Helper()
	c := bedrock.NewChatCompletions("us-east-1", transport.Bearer(key))
	rec := &cassette.Recorder{}
	c.Transport.HTTP = &http.Client{Transport: rec}
	t.Cleanup(func() {
		if err := rec.Save("../../testdata/cassettes/v2/bedrock-chat/" + strings.ReplaceAll(t.Name(), ":", "_") + ".json"); err != nil {
			t.Error(err)
		}
	})
	return c
}

func TestLiveChatText(t *testing.T) {
	key := testenv.Key(t, "FANTASY_BEDROCK_API_KEY")
	for _, model := range chatModels {
		t.Run(model, func(t *testing.T) {
			c := liveChat(t, key)
			r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
				Model:     model,
				MaxTokens: 512,
				Messages:  []fantasy.Message{fantasy.User("Reply with exactly the word: pineapple")},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("finish %v usage %+v parts %d text %q", r.Finish, r.Usage, len(r.Message.Parts), r.Text())
			if !strings.Contains(strings.ToLower(r.Text()), "pineapple") || r.Usage.OutputTokens == 0 || r.Finish != fantasy.FinishStop {
				t.Fatalf("text %q finish %v usage %+v", r.Text(), r.Finish, r.Usage)
			}
		})
	}
}

func TestLiveChatTools(t *testing.T) {
	key := testenv.Key(t, "FANTASY_BEDROCK_API_KEY")
	for _, model := range chatModels {
		t.Run(model, func(t *testing.T) {
			c := liveChat(t, key)
			add := agent.NewTool("add", "Add two integers.", func(_ context.Context, in addIn) (string, error) {
				return strconv.Itoa(in.A + in.B), nil
			})
			a := &agent.Agent{
				Model: c,
				Request: fantasy.Request{
					Model:     model,
					MaxTokens: 1024,
					System:    []fantasy.Part{fantasy.TextPart("Always use the add tool for arithmetic. Answer with just the number.")},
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
		})
	}
}

func TestLiveChatErrors(t *testing.T) {
	key := testenv.Key(t, "FANTASY_BEDROCK_API_KEY")
	for _, tc := range []struct {
		name, model, key string
		kind             fantasy.ErrorKind
	}{
		// Bedrock answers 400 validation_error, not 404, for an id it does not know.
		{"unknown model", "openai.gpt-oss-nope-1:0", key, fantasy.ErrInvalidRequest},
		{"converse-only model", "us.amazon.nova-micro-v1:0", key, fantasy.ErrNotFound},
		{"bad key", chatModels[0], "ABSKbm90LWEta2V5", fantasy.ErrAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := liveChat(t, tc.key)
			_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
				Model:     tc.model,
				MaxTokens: 16,
				Messages:  []fantasy.Message{fantasy.User("hi")},
			})
			fe, _ := err.(*fantasy.Error)
			if fe == nil || fe.Kind != tc.kind {
				t.Fatalf("err %v (kind %v), want %v", err, fantasy.KindOf(err), tc.kind)
			}
			t.Logf("%s: status %d code %q msg %q rid %q", tc.name, fe.Status, fe.Code, fe.Message, fe.RequestID)
		})
	}
}

// TestLiveChatReasoningEffort checks Bedrock accepts reasoning_effort for
// gpt-oss. Reasoning still arrives inline as <reasoning> text.
func TestLiveChatReasoningEffort(t *testing.T) {
	c := liveChat(t, testenv.Key(t, "FANTASY_BEDROCK_API_KEY"))
	r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
		Model:     chatModels[0],
		MaxTokens: 512,
		Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortLow},
		Messages:  []fantasy.Message{fantasy.User("Reply with exactly the word: kiwi")},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("finish %v usage %+v text %q", r.Finish, r.Usage, r.Text())
	if !strings.HasSuffix(r.Text(), "kiwi") || r.Finish != fantasy.FinishStop {
		t.Fatalf("text %q finish %v", r.Text(), r.Finish)
	}
}
