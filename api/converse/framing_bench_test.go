package converse_test

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/transport"
)

type replay struct{ body []byte }

func (r replay) RoundTrip(req *http.Request) (*http.Response, error) {
	io.Copy(io.Discard, req.Body)
	req.Body.Close()
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}},
		Body: io.NopCloser(bytes.NewReader(r.body)), Request: req}, nil
}

// BenchmarkStreamParseFramed is the whole client path over the long
// stream in eventstream frames, as Bedrock sends it.
func BenchmarkStreamParseFramed(b *testing.B) {
	spec := benchfixture.Long(benchfixture.Converse)
	c := &converse.Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: replay{spec.Body()}}}, Adapter: bedrock.ConverseAdapter()}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
	b.ReportAllocs()
	for b.Loop() {
		for _, err := range c.Stream(b.Context(), req) {
			if err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}
