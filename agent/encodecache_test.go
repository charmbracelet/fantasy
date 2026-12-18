package agent

import (
	"bytes"
	"context"
	"io"
	"iter"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/transport"
)

// stepServer answers request n with agent step n's recorded reply and
// keeps every request body.
type stepServer struct {
	api    string
	bodies [][]byte
}

func (s *stepServer) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	reply := benchfixture.Step(s.api, len(s.bodies)).Body()
	s.bodies = append(s.bodies, b)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {benchfixture.ContentType(s.api)}},
		Body: io.NopCloser(bytes.NewReader(reply)), Request: r}, nil
}

// hide wraps a model so the agent cannot find its encoder.
type hide struct{ m fantasy.Model }

func (h hide) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	return h.m.Stream(ctx, req)
}

// TestEncodeCacheBodies runs the same tool loop with the agent's encode
// cache and without it: every request body must be the same, including
// those after the app edits history between runs, and the cache must be
// used.
func TestEncodeCacheBodies(t *testing.T) {
	run := func(wrap func(fantasy.Model) fantasy.Model) ([][]byte, *State) {
		srv := &stepServer{api: benchfixture.Messages}
		m := wrap(&messages.Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: srv}}})
		n := 0
		view := Tool{Name: "view", Schema: []byte(benchfixture.ToolByName("view").Schema), Run: func(context.Context, fantasy.ToolCall) (Result, error) {
			n++
			return Text(benchfixture.FileBody(n)), nil
		}}
		a := &Agent{Model: m, Tools: []Tool{view}, Request: fantasy.Request{Model: "claude-sonnet-4-5", System: []fantasy.Part{fantasy.TextPart(benchfixture.SystemPrompt())}}}
		s := &State{Messages: []fantasy.Message{fantasy.User("read everything")}}
		for round := range 2 {
			steps := 0
			for ev, err := range a.Run(t.Context(), s) {
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := ev.(StepDone); ok {
					if steps++; steps == 6 {
						break
					}
				}
			}
			// The app edits history between runs: a cache hint on an old
			// message and a new user turn.
			s.Messages[1].Parts[0].Cache = &fantasy.CacheHint{}
			s.Messages = append(s.Messages, fantasy.User("and again "+string(rune('a'+round))))
		}
		return srv.bodies, s
	}
	cached, s := run(func(m fantasy.Model) fantasy.Model { return m })
	plain, _ := run(func(m fantasy.Model) fantasy.Model { return hide{m} })
	if s.encode == nil {
		t.Fatal("the agent kept no encode cache")
	}
	if len(cached) != len(plain) || len(cached) < 10 {
		t.Fatalf("%d cached requests, %d plain", len(cached), len(plain))
	}
	for i := range cached {
		if !bytes.Equal(cached[i], plain[i]) {
			t.Fatalf("request %d differs with the encode cache:\n got %.500s\nwant %.500s", i, cached[i], plain[i])
		}
	}
}

// BenchmarkSession is the comparison harness's agent session in process:
// 30 tool steps over chat completions with the recorded step replies, 20
// tools, a 20 KB system prompt and 40 KB tool results. api is the same
// conversation driven without the agent, rebuilding the request from the
// app's history each step, as the harness's API sessions do.
func BenchmarkSession(b *testing.B) {
	const steps = 30
	api := benchfixture.ChatCompletions
	conv := benchfixture.Base()
	results := make([]string, steps)
	for i := range results {
		results[i] = benchfixture.FileBody(i)
	}
	newModel := func() fantasy.Model {
		return &chatcompletions.Client{Transport: transport.Client{BaseURL: "http://fake/v1", HTTP: &http.Client{Transport: &stepServer{api: api}}}}
	}
	b.Run("agent", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			n := 0
			var tools []Tool
			for _, t := range conv.Tools {
				tools = append(tools, Tool{Name: t.Name, Description: t.Description, Schema: []byte(t.Schema),
					Run: func(context.Context, fantasy.ToolCall) (Result, error) { n++; return Text(results[(n-1)%steps]), nil }})
			}
			a := &Agent{Model: newModel(), Tools: tools, Request: fantasy.Request{Model: "m", MaxTokens: conv.MaxTokens, System: []fantasy.Part{fantasy.TextPart(conv.System)}}}
			s := &State{Messages: benchfixture.History(conv.Messages)}
			done := 0
			for ev, err := range a.Run(b.Context(), s) {
				if err != nil {
					b.Fatal(err)
				}
				if _, ok := ev.(StepDone); ok {
					if done++; done == steps {
						break
					}
				}
			}
		}
	})
	b.Run("api", func(b *testing.B) {
		b.ReportAllocs()
		tools := benchfixture.ToolSpecs(conv.Tools)
		for b.Loop() {
			m := newModel()
			c := *conv
			c.Messages = append(make([]benchfixture.Msg, 0, 1+2*steps), conv.Messages...)
			for i := range steps {
				req := &fantasy.Request{Model: "m", MaxTokens: c.MaxTokens, System: []fantasy.Part{fantasy.TextPart(c.System)}, Messages: benchfixture.History(c.Messages), Tools: tools}
				var acc fantasy.Accumulator
				for ev, err := range m.Stream(b.Context(), req) {
					if err != nil {
						b.Fatal(err)
					}
					acc.Add(ev)
				}
				var text string
				var call benchfixture.Call
				for _, p := range acc.Response().Message.Parts {
					switch p.Kind {
					case fantasy.PartText:
						text += p.Text
					case fantasy.PartToolCall:
						call = benchfixture.Call{ID: p.ToolCall.ID, Name: p.ToolCall.Name, Args: string(p.ToolCall.Input)}
					}
				}
				c.AddStep(text, call, results[i])
			}
		}
	})
}
