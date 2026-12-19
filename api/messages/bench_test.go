package messages

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// The fixtures are internal/benchfixture's, shared with every API package
// and with benchmarks/: a ~1.8 MB request of real Go source and a long
// stream tiled from recorded Messages events (thinking, text with code,
// two tool calls).

func benchRequest() *fantasy.Request {
	r := benchfixture.Request(benchfixture.Big())
	r.System[0].Cache = &fantasy.CacheHint{}
	return r
}

func benchLong() benchfixture.Spec { return benchfixture.Long(benchfixture.Messages) }

func benchTiny() string { return string(benchfixture.Tiny(benchfixture.Messages).Body()) }

// discard drains the request body and answers with body.
type discard struct {
	body string
	n    *int64
}

func (d discard) RoundTrip(r *http.Request) (*http.Response, error) {
	n, _ := io.Copy(io.Discard, r.Body)
	r.Body.Close()
	if d.n != nil {
		*d.n = n
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(d.body)), Request: r}, nil
}

func drain(b *testing.B, c *Client, req *fantasy.Request) {
	for _, err := range c.Stream(b.Context(), req) {
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEncode is conversion plus encoding of a ~1.8 MB request.
func BenchmarkEncode(b *testing.B) {
	req := benchRequest()
	var n int
	b.ReportAllocs()
	for b.Loop() {
		w, err := NewRequest(req, nil)
		if err != nil {
			b.Fatal(err)
		}
		body, release, err := encode(w, nil)
		if err != nil {
			b.Fatal(err)
		}
		n = len(body)
		release()
	}
	b.ReportMetric(float64(n), "body-bytes")
}

// BenchmarkStreamEncode is the whole client path for the large request.
func BenchmarkStreamEncode(b *testing.B) {
	var n int64
	c := &Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{benchTiny(), &n}}, Auth: transport.Header("x-api-key", "x")}}
	req := benchRequest()
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c, req)
	}
	b.ReportMetric(float64(n), "body-bytes")
}

// BenchmarkStreamParse is the whole client path over the long stream.
func BenchmarkStreamParse(b *testing.B) {
	spec := benchLong()
	c := &Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{body: string(spec.Body())}}}}
	req := &fantasy.Request{Model: "m", MaxTokens: 10, Messages: []fantasy.Message{fantasy.User("hi")}}
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c, req)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}

// BenchmarkStreamParseCaptureExtra is BenchmarkStreamParse with
// Options.CaptureExtra on: the cost of copying unmodeled response members
// into ResponseInfo.Extra.
func BenchmarkStreamParseCaptureExtra(b *testing.B) {
	spec := benchLong()
	c := &Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{body: string(spec.Body())}}}}
	req := &fantasy.Request{Model: "m", MaxTokens: 10, Messages: []fantasy.Message{fantasy.User("hi")}, Options: []fantasy.Option{&Options{CaptureExtra: true}}}
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c, req)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}

// BenchmarkDecode is the decoder alone: SSE framing to fantasy events.
func BenchmarkDecode(b *testing.B) {
	spec := benchLong()
	body := spec.Body()
	var r bytes.Reader
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		r.Reset(body)
		s := &stream{model: "m"}
		s.run(sse.NewReader(&r), func(fantasy.Event, error) bool { return true })
		if !s.done {
			b.Fatal(s.err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}
