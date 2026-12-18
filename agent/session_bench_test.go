package agent

import (
	"context"
	"encoding/json/jsontext"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/messages"
	bf "charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/transport"
)

var (
	sessionStepsFlag = flag.Int("session.steps", 30, "agent tool steps per session")
	sessionCallsFlag = flag.Int("session.calls", 0, "tool calls per step (0: both 1 and 3)")
	sessionProcsFlag = flag.Int("session.procs", 0, "GOMAXPROCS to run (0: both 1 and 4)")
)

// sessionFakeTransport answers request n with bodies[n] (the last body
// repeats), discarding the request body with io.Copy(io.Discard) so the
// library's own allocations dominate the profile.
type sessionFakeTransport struct {
	bodies   []string
	n        int
	reqBytes int64
	body     strings.Reader
	header   http.Header
}

type sessionBodyReader struct{ strings.Reader }

func (*sessionBodyReader) Close() error { return nil }

func (f *sessionFakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	n, _ := io.Copy(io.Discard, req.Body)
	req.Body.Close()
	f.reqBytes += n
	i := f.n
	f.n++
	if i >= len(f.bodies) {
		i = len(f.bodies) - 1
	}
	f.body.Reset(f.bodies[i])
	return &http.Response{StatusCode: 200, Header: f.header, Body: &sessionBodyReader{f.body}, Request: req}, nil
}

func sessionChunk(s string, n int) []string {
	out := make([]string, 0, n)
	pos := 0
	for i := 0; i < n-1 && pos < len(s); i++ {
		end := min(len(s), pos+(len(s)-pos)/(n-i))
		for end < len(s) && !utf8.RuneStart(s[end]) {
			end++
		}
		out = append(out, s[pos:end])
		pos = end
	}
	if pos < len(s) {
		out = append(out, s[pos:])
	}
	return out
}

func sessionReasoningDeltas(step int) []string {
	s := fmt.Sprintf("I should read api/chatcompletions/stream.go and api/messages/stream.go for step %d.\n"+
		"\tfor ev, err := range c.Stream(ctx, req) {\n\t\tif err != nil { return err }\n\t}\n", step)
	return sessionChunk(s, 16)
}

// sessionBodies builds the streamed replies for a session: steps tool
// steps with ncalls calls each, then a final text-only reply.
func sessionBodies(api string, steps, ncalls int) []string {
	bodies := make([]string, 0, steps+1)
	for i := range steps {
		s := bf.Step(api, i)
		s.Reasoning = sessionReasoningDeltas(i)
		if ncalls != 1 {
			calls := make([]bf.StreamCall, 0, ncalls)
			for j := range ncalls {
				c := bf.StepCall(i*ncalls + j)
				calls = append(calls, bf.StreamCall{
					ID:    fmt.Sprintf("call_%d_%d", i, j),
					Name:  c.Name,
					Frags: sessionChunk(c.Args, 4),
				})
			}
			s.Calls = calls
		}
		bodies = append(bodies, string(s.Body()))
	}
	bodies = append(bodies, string(bf.Final(api).Body()))
	return bodies
}

func sessionModel(api string, rt *sessionFakeTransport) fantasy.Model {
	hc := &http.Client{Transport: rt}
	if api == bf.ChatCompletions {
		return &chatcompletions.Client{Transport: transport.Client{BaseURL: "http://fake/v1", HTTP: hc, Auth: transport.Bearer("x")}}
	}
	return &messages.Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: hc, Auth: transport.Header("x-api-key", "x")}}
}

func runSessionBench(b *testing.B, api string, ncalls, steps int) {
	bodies := sessionBodies(api, steps, ncalls)
	rt := &sessionFakeTransport{bodies: bodies, header: http.Header{"Content-Type": {"text/event-stream"}}}
	m := sessionModel(api, rt)

	results := make([]string, steps*ncalls)
	for i := range results {
		results[i] = bf.FileBody(i)
	}
	var calls atomic.Int64
	tools := make([]Tool, 0, len(bf.Tools()))
	for _, t := range bf.Tools() {
		tools = append(tools, Tool{
			Name: t.Name, Description: t.Description, Schema: jsontext.Value(t.Schema), Parallel: true,
			Run: func(context.Context, fantasy.ToolCall) (Result, error) {
				n := calls.Add(1) - 1
				return Text(results[int(n)%len(results)]), nil
			},
		})
	}
	a := &Agent{Model: m, Tools: tools, Request: fantasy.Request{
		Model: "m", MaxTokens: 4096, System: []fantasy.Part{fantasy.TextPart(bf.SystemPrompt())}}}
	base := runtime.NumGoroutine()
	var totalReq int64
	b.ReportAllocs()
	for b.Loop() {
		calls.Store(0)
		rt.n = 0
		rt.reqBytes = 0
		s := &State{Messages: []fantasy.Message{fantasy.User("Read the files under api/ and explain how streaming works.")}}
		done := 0
		for ev, err := range a.Run(b.Context(), s) {
			if err != nil {
				b.Fatal(err)
			}
			if _, ok := ev.(StepDone); ok {
				done++
			}
		}
		if done != steps+1 || calls.Load() != int64(steps*ncalls) {
			b.Fatalf("%s: %d StepDone, %d tool runs; want %d, %d", api, done, calls.Load(), steps+1, steps*ncalls)
		}
		totalReq += rt.reqBytes
	}
	runtime.GC()
	after := runtime.NumGoroutine()
	fmt.Fprintf(os.Stderr, "%s/calls=%d/procs=%d: goroutines before=%d after=%d\n", api, ncalls, runtime.GOMAXPROCS(0), base, after)
	b.ReportMetric(float64(steps), "steps")
	b.ReportMetric(float64(totalReq)/float64(b.N), "req-bytes/op")
}

// BenchmarkSessionTools runs a whole agent session of 30 tool steps with
// one or three parallel tool calls per step, at GOMAXPROCS 1 and 4.
func BenchmarkSessionTools(b *testing.B) {
	steps := *sessionStepsFlag
	APIs := []string{bf.ChatCompletions, bf.Messages}
	callCounts := []int{1, 3}
	if *sessionCallsFlag != 0 {
		callCounts = []int{*sessionCallsFlag}
	}
	procCounts := []int{1, 4}
	if *sessionProcsFlag != 0 {
		procCounts = []int{*sessionProcsFlag}
	}
	for _, api := range APIs {
		for _, ncalls := range callCounts {
			for _, procs := range procCounts {
				b.Run(fmt.Sprintf("%s/calls=%d/procs=%d", api, ncalls, procs), func(b *testing.B) {
					old := runtime.GOMAXPROCS(procs)
					defer runtime.GOMAXPROCS(old)
					runSessionBench(b, api, ncalls, steps)
				})
			}
		}
	}
}
