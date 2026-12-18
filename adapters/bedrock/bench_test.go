package bedrock

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/transport"
)

// The streams are internal/benchfixture's long replies tiled from recorded
// Bedrock events (reasoning, text mixed with code, two tool calls whose
// arguments carry real source), in eventstream framing: the same fixture
// as api/converse, api/messages and benchmarks/, so the numbers compare.

func replayClient(body []byte) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}
}

// benchStream runs the whole client path over spec and checks every delta
// arrived.
func benchStream(b *testing.B, spec benchfixture.Spec, m fantasy.Model, model string) {
	req := &fantasy.Request{Model: model, MaxTokens: 10, Messages: []fantasy.Message{fantasy.User("hi")}}
	b.SetBytes(int64(len(spec.Body())))
	b.ReportAllocs()
	for b.Loop() {
		deltas := 0
		for ev, err := range m.Stream(b.Context(), req) {
			if err != nil {
				b.Fatal(err)
			}
			switch ev.Kind {
			case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
				deltas++
			}
		}
		if deltas != spec.Deltas() {
			b.Fatalf("%d deltas, want %d", deltas, spec.Deltas())
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}

// BenchmarkConverseStream is the whole Converse client path: transport,
// raw eventstream decoder, payload decoding and the converse event
// machine.
func BenchmarkConverseStream(b *testing.B) {
	spec := benchfixture.Long(benchfixture.Converse)
	c := NewConverse("us-east-1", transport.Bearer("k"))
	c.Transport.HTTP = replayClient(spec.Body())
	benchStream(b, spec, c, "us.anthropic.claude-haiku-4-5-20251001-v1:0")
}

// BenchmarkStream is the whole InvokeModel client path: transport,
// eventstream and base64 chunk decoder, and the messages event machine.
func BenchmarkStream(b *testing.B) {
	spec := benchfixture.Long(benchfixture.Invoke)
	c := NewMessages("us-east-1", transport.Bearer("k"))
	c.Transport.HTTP = replayClient(spec.Body())
	benchStream(b, spec, c, "us.anthropic.claude-haiku-4-5-20251001-v1:0")
}

// BenchmarkDecoder is the InvokeModel eventstream decoder alone (frames,
// CRCs, base64 chunks) over the long stream.
func BenchmarkDecoder(b *testing.B) {
	spec := benchfixture.Long(benchfixture.Invoke)
	stream := spec.Body()
	n := len(spec.Frames())
	r := bytes.NewReader(stream)
	b.SetBytes(int64(len(stream)))
	b.ReportAllocs()
	for b.Loop() {
		r.Reset(stream)
		d := newDecoder(r, messages.API)
		got := 0
		for d.Next() {
			got++
		}
		if got != n || d.Err() != nil {
			b.Fatal(got, n, d.Err())
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/event")
}
