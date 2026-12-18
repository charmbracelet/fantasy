// Package sessionbench benchmarks a whole agent session (growing history,
// tools, reasoning) over a fake transport that discards the request body
// without retaining it, so library allocations are visible.
package sessionbench

import (
	"context"
	"encoding/json/jsontext"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/messages"
	bf "charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/transport"
)

var (
	stepsFlag        = flag.Int("steps", 30, "agent tool steps per session")
	goroutineProfile = flag.String("goroutineprofile", "", "write a goroutine profile after the benchmark")
)

// fakeTransport answers request n with bodies[n] (the last body repeats),
// discarding the request body with io.Copy(io.Discard) so nothing is
// retained and the library's own allocations dominate the profile.
type fakeTransport struct {
	bodies   []string
	n        int
	reqBytes int64
	body     bodyReader
	header   http.Header
}

type bodyReader struct{ strings.Reader }

func (*bodyReader) Close() error { return nil }

func (f *fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	n, _ := io.Copy(io.Discard, req.Body)
	req.Body.Close()
	f.reqBytes += n
	i := f.n
	f.n++
	if i >= len(f.bodies) {
		i = len(f.bodies) - 1
	}
	f.body.Reset(f.bodies[i])
	return &http.Response{StatusCode: 200, Header: f.header, Body: &f.body, Request: req}, nil
}

// chunk splits s into n pieces at rune boundaries.
func chunk(s string, n int) []string {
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

// reasoningDeltas is a short code-flavoured thinking stream (escapes for
// jsonw.AppendQuote), varied per step by the file path.
func reasoningDeltas(step int) []string {
	s := fmt.Sprintf("I should read api/chatcompletions/stream.go and api/messages/stream.go for step %d.\n"+
		"\tfor ev, err := range c.Stream(ctx, req) {\n\t\tif err != nil { return err }\n\t}\n", step)
	return chunk(s, 16)
}

func sessionBodies(api string, steps int) []string {
	bodies := make([]string, 0, steps+1)
	for i := range steps {
		s := bf.Step(api, i)
		s.Reasoning = reasoningDeltas(i)
		bodies = append(bodies, string(s.Body()))
	}
	bodies = append(bodies, string(bf.Final(api).Body()))
	return bodies
}

func runSession(b *testing.B, api string, m fantasy.Model, rt *fakeTransport, steps int, results []string) {
	tools := make([]agent.Tool, 0, len(bf.Tools()))
	n := 0
	for _, t := range bf.Tools() {
		tools = append(tools, agent.Tool{Name: t.Name, Description: t.Description, Schema: jsontext.Value(t.Schema),
			Run: func(context.Context, fantasy.ToolCall) (agent.Result, error) {
				r := results[n%len(results)]
				n++
				return agent.Text(r), nil
			}})
	}
	a := &agent.Agent{Model: m, Tools: tools, Request: fantasy.Request{
		Model: "m", MaxTokens: 4096, System: []fantasy.Part{fantasy.TextPart(bf.SystemPrompt())}}}
	base := runtime.NumGoroutine()
	var totalReq int64
	b.ReportAllocs()
	for b.Loop() {
		n = 0
		rt.n = 0
		rt.reqBytes = 0
		s := &agent.State{Messages: []fantasy.Message{fantasy.User("Read the files under api/ and explain how streaming works.")}}
		done := 0
		for ev, err := range a.Run(b.Context(), s) {
			if err != nil {
				b.Fatal(err)
			}
			if _, ok := ev.(agent.StepDone); ok {
				done++
			}
		}
		if done != steps+1 || n != steps {
			b.Fatalf("%s: %d StepDone, %d tool runs; want %d, %d", api, done, n, steps+1, steps)
		}
		totalReq += rt.reqBytes
	}
	runtime.GC()
	after := runtime.NumGoroutine()
	fmt.Fprintf(os.Stderr, "%s: goroutines before=%d after=%d\n", api, base, after)
	if *goroutineProfile != "" {
		f, err := os.Create(*goroutineProfile)
		if err != nil {
			b.Fatal(err)
		}
		pprof.Lookup("goroutine").WriteTo(f, 1)
		f.Close()
	}
	b.ReportMetric(float64(steps), "steps")
	b.ReportMetric(float64(totalReq)/float64(b.N), "req-bytes/op")
}

func BenchmarkSession(b *testing.B) {
	steps := *stepsFlag
	results := make([]string, steps)
	for i := range results {
		results[i] = bf.FileBody(i)
	}
	for _, api := range []string{bf.ChatCompletions, bf.Messages} {
		b.Run(api, func(b *testing.B) {
			rt := &fakeTransport{bodies: sessionBodies(api, steps), header: http.Header{"Content-Type": {"text/event-stream"}}}
			hc := &http.Client{Transport: rt}
			var m fantasy.Model
			if api == bf.ChatCompletions {
				m = &chatcompletions.Client{Transport: transport.Client{BaseURL: "http://fake/v1", HTTP: hc, Auth: transport.Bearer("x")}}
			} else {
				m = &messages.Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: hc, Auth: transport.Header("x-api-key", "x")}}
			}
			runSession(b, api, m, rt, steps, results)
		})
	}
}
