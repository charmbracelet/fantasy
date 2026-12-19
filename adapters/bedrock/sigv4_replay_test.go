package bedrock

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/internal/cassette"
)

// TestSigV4Replay replays the live SigV4 recordings offline, so the signed
// path is covered without AWS credentials. The recorder scrubs the
// Authorization header, so the fake signer's bytes never need to match.
func TestSigV4Replay(t *testing.T) {
	const model = "us.anthropic.claude-haiku-4-5-20251001-v1:0"
	for _, tc := range []struct {
		file  string
		req   *fantasy.Request
		check func(*testing.T, *fantasy.Response, *agent.State)
	}{
		{"TestLiveSigV4Text", &fantasy.Request{
			Model: model, MaxTokens: 64,
			Messages: []fantasy.Message{fantasy.User("Reply with exactly the word: pineapple")},
		}, func(t *testing.T, r *fantasy.Response, _ *agent.State) {
			if !strings.Contains(strings.ToLower(r.Text()), "pineapple") || r.Usage.OutputTokens == 0 {
				t.Fatalf("text %q usage %+v", r.Text(), r.Usage)
			}
			if r.Finish != fantasy.FinishStop {
				t.Errorf("finish %v", r.Finish)
			}
		}},
		{"TestLiveSigV4ThinkingTools", &fantasy.Request{
			Model: model, MaxTokens: 4096,
			Reasoning: &fantasy.ReasoningConfig{Budget: 1024},
			System:    []fantasy.Part{fantasy.TextPart("Use the add tool for arithmetic. Answer with just the number.")},
			Messages:  []fantasy.Message{fantasy.User("What is 19 + 23?")},
		}, func(t *testing.T, _ *fantasy.Response, s *agent.State) {
			if got := s.Messages[len(s.Messages)-1].Text(); !strings.Contains(got, "42") {
				t.Fatalf("answer %q", got)
			}
		}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			is, err := cassette.Load("../../testdata/cassettes/v2/bedrock/" + tc.file + ".json")
			if err != nil {
				t.Skip(err)
			}
			c := NewMessages("us-east-1", fakeSigV4())
			c.Transport.HTTP = &http.Client{Transport: cassette.NewReplayer(is)}
			add := agent.NewTool("add", "Add two integers.", func(_ context.Context, in struct {
				A int `json:"a"`
				B int `json:"b"`
			}) (string, error) {
				return strconv.Itoa(in.A + in.B), nil
			})
			a := &agent.Agent{Model: c, Tools: []agent.Tool{add}, Request: *tc.req}
			s := &agent.State{Messages: tc.req.Messages}
			var signed int
			var last *fantasy.Response
			for ev, err := range a.Run(t.Context(), s) {
				if err != nil {
					t.Fatal(err)
				}
				if d, ok := ev.(agent.ResponseDone); ok {
					last = d.Response
					for _, p := range d.Response.Message.Parts {
						if p.Kind == fantasy.PartReasoning && len(p.Reasoning.Signature) > 0 {
							signed++
						}
					}
				}
			}
			if tc.file == "TestLiveSigV4ThinkingTools" && signed == 0 {
				t.Error("no signed thinking in the replay")
			}
			tc.check(t, last, s)
		})
	}
}
