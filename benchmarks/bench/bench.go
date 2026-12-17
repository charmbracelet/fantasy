// Package bench runs the workloads against each library.
package bench

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy/v2/benchmarks/fixture"
	"charm.land/fantasy/v2/benchmarks/libs"
)

// Small is the request used when the reply is what's measured.
func Small() *fixture.Conv {
	return &fixture.Conv{Model: "m", MaxTokens: 4096, Messages: []fixture.Msg{{Role: "user", Text: "hi"}}}
}

// Server replies to every POST with body after draining the request.
func Server(body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, body)
	}))
}

// SessionServer answers each request with fixture.Step(n), picking the
// wire format from the path.
func SessionServer() *httptest.Server {
	var n atomic.Int64
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		api := fixture.OpenAI
		if strings.HasSuffix(r.URL.Path, "/messages") {
			api = fixture.Anthropic
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, fixture.Step(int(n.Add(1))).Body(api))
	}))
}

// Capture is a RoundTripper that never touches the network: it counts
// (and optionally keeps) the request body and replies with Reply.
type Capture struct {
	Reply string
	Keep  bool
	Body  bytes.Buffer
	N     int64
}

func (c *Capture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.Body.Reset()
	var err error
	if c.Keep {
		c.N, err = c.Body.ReadFrom(r.Body)
	} else {
		c.N, err = io.Copy(io.Discard, r.Body)
	}
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(c.Reply)), Request: r}, nil
}

func send(b *testing.B, c libs.Client, req any, first func()) {
	if _, err := c.Send(context.Background(), req, first); err != nil {
		b.Fatal(err)
	}
}

// Encode sends the 1.8 MB request through l's public API to a capturing
// RoundTripper. The request is built once, outside the loop, so the
// numbers are the library's own conversion, encoding and send.
func Encode(l libs.Lib) func(*testing.B) {
	return func(b *testing.B) {
		rt := &Capture{Reply: fixture.Tiny().Body(l.API)}
		c := l.New("http://fake.invalid", &http.Client{Transport: rt})
		req := c.Build(fixture.Big())
		b.ReportAllocs()
		for b.Loop() {
			send(b, c, req, nil)
		}
		b.ReportMetric(float64(rt.N), "body-bytes")
	}
}

// Parse streams the 5,000-delta reply over loopback.
func Parse(l libs.Lib) func(*testing.B) {
	return func(b *testing.B) {
		spec := fixture.Long()
		srv := Server(spec.Body(l.API))
		defer srv.Close()
		c := l.New(srv.URL, srv.Client())
		req := c.Build(Small())
		b.ReportAllocs()
		for b.Loop() {
			send(b, c, req, nil)
		}
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
	}
}

// TTFE measures from the call to the first content delta over loopback,
// on a warm connection.
func TTFE(l libs.Lib) func(*testing.B) {
	return func(b *testing.B) {
		srv := Server(fixture.Tiny().Body(l.API))
		defer srv.Close()
		c := l.New(srv.URL, srv.Client())
		req := c.Build(Small())
		var total time.Duration
		b.ReportAllocs()
		for b.Loop() {
			t0 := time.Now()
			send(b, c, req, func() { total += time.Since(t0) })
		}
		b.ReportMetric(float64(total.Nanoseconds())/float64(b.N)/1e3, "µs-to-first")
	}
}

// SessionStats is what cmd/session prints as JSON.
type SessionStats struct {
	TotalAlloc, Mallocs, NumGC uint64
	StartRSS, PeakRSS          int64
	Seconds                    float64
}
