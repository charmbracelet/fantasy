package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// The fixtures are internal/benchfixture's, shared with every API package
// and with the comparison harness in benchmarks/: a ~1.8 MB request whose
// tool results are real Go source, and a long stream tiled from recorded
// chat-completions events (reasoning, text with code, two tool calls).

func benchRequest() *fantasy.Request { return benchfixture.Request(benchfixture.Big()) }

func benchLong() benchfixture.Spec { return benchfixture.Long(benchfixture.ChatCompletions) }

func benchTiny() string { return string(benchfixture.Tiny(benchfixture.ChatCompletions).Body()) }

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

func drain(b *testing.B, s func(func(fantasy.Event, error) bool)) {
	for _, err := range s {
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEncode is the full Stream call: convert, encode, send, parse a
// tiny reply.
func BenchmarkEncode(b *testing.B) {
	var n int64
	c := &Client{Transport: transport.Client{BaseURL: "http://fake/v1", HTTP: &http.Client{Transport: discard{benchTiny(), &n}}}}
	req := benchRequest()
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c.Stream(b.Context(), req))
	}
	b.ReportMetric(float64(n), "body-bytes")
}

// BenchmarkEncodeOnly isolates the encoder on a prepared wire request.
func BenchmarkEncodeOnly(b *testing.B) {
	w, err := NewRequest(benchRequest(), nil)
	if err != nil {
		b.Fatal(err)
	}
	var size int
	b.ReportAllocs()
	for b.Loop() {
		body, err := encode(w, nil)
		if err != nil {
			b.Fatal(err)
		}
		size = len(body.Bytes())
		body.Release()
	}
	b.SetBytes(int64(size))
}

// BenchmarkParse is a full Stream call over the long reply.
func BenchmarkParse(b *testing.B) {
	spec := benchLong()
	c := &Client{Transport: transport.Client{BaseURL: "http://fake/v1", HTTP: &http.Client{Transport: discard{body: string(spec.Body())}}}}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c.Stream(b.Context(), req))
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}

// BenchmarkParseCaptureExtra is BenchmarkParse with Options.CaptureExtra on:
// the cost of copying unmodeled response members into ResponseInfo.Extra.
func BenchmarkParseCaptureExtra(b *testing.B) {
	spec := benchLong()
	c := &Client{Transport: transport.Client{BaseURL: "http://fake/v1", HTTP: &http.Client{Transport: discard{body: string(spec.Body())}}}}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}, Options: []fantasy.Option{&Options{CaptureExtra: true}}}
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c.Stream(b.Context(), req))
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}

// BenchmarkParseCollect adds Collect, i.e. what fantasy.Generate costs.
func BenchmarkParseCollect(b *testing.B) {
	spec := benchLong()
	c := &Client{Transport: transport.Client{BaseURL: "http://fake/v1", HTTP: &http.Client{Transport: discard{body: string(spec.Body())}}}}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := fantasy.Generate(b.Context(), c, req); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}

// BenchmarkDecodeChunk is the per-chunk decoder alone, on a recorded
// text chunk.
func BenchmarkDecodeChunk(b *testing.B) {
	data := []byte(benchfixture.Spec{API: benchfixture.ChatCompletions, Text: []string{" token1"}}.Events()[1].Data)
	var d ChunkDecoder
	var c Chunk
	b.ReportAllocs()
	for b.Loop() {
		if err := d.Decode(data, &c); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEvents excludes HTTP: SSE framing, decode and events only.
func BenchmarkEvents(b *testing.B) {
	spec := benchLong()
	body := spec.Body()
	b.ReportAllocs()
	for b.Loop() {
		for _, err := range events(sse.NewReader(bytes.NewReader(body)), "m", nil, false) {
			if err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}

// BenchmarkQuote compares the request string escaper with jsontext's on a
// 40 KB tool result, so the ratio holds even on a loaded machine.
func BenchmarkQuote(b *testing.B) {
	s := benchfixture.FileBody(1)
	buf := make([]byte, 0, 2*len(s))
	b.Run("appendQuote", func(b *testing.B) {
		b.SetBytes(int64(len(s)))
		for b.Loop() {
			buf = jsonw.AppendQuote(buf[:0], s)
		}
	})
	b.Run("jsontext", func(b *testing.B) {
		b.SetBytes(int64(len(s)))
		for b.Loop() {
			buf, _ = jsontext.AppendQuote(buf[:0], s)
		}
	})
}

// BenchmarkEventsTags is BenchmarkEvents with ReasoningTags on: recorded
// deltas, the first half wrapped per chunk as Bedrock's gpt-oss sends
// reasoning.
func BenchmarkEventsTags(b *testing.B) {
	spec := benchLong()
	deltas := append(append([]string(nil), spec.Reasoning...), spec.Text...)
	for i := range len(deltas) / 2 {
		deltas[i] = "<reasoning>" + deltas[i] + "</reasoning>"
	}
	body := benchfixture.Spec{API: benchfixture.ChatCompletions, Text: deltas}.Body()
	tags := &Tags{Open: "<reasoning>", Close: "</reasoning>"}
	b.ReportAllocs()
	for b.Loop() {
		s := newStream("m", nil, func(_ fantasy.Event, err error) bool {
			if err != nil {
				b.Fatal(err)
			}
			return true
		}, false)
		s.tags = newTagSplitter(tags)
		s.run(sse.NewReader(bytes.NewReader(body)), nil, nil)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(len(deltas)), "ns/delta")
}

// BenchmarkStreamChunks measures the server stream encoder on a fixed
// event sequence: 1000 text deltas and 1000 tool argument deltas.
func BenchmarkStreamChunks(b *testing.B) {
	evs := make([]fantasy.Event, 0, 2005)
	evs = append(evs,
		fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "x", Model: "m"}},
		fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
	)
	for i := 0; i < 1000; i++ {
		evs = append(evs, fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "token "})
	}
	evs = append(evs, fantasy.Event{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f"}}})
	for i := 0; i < 1000; i++ {
		evs = append(evs, fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `{"a":1,"b":[1,2,3],`})
	}
	evs = append(evs, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop, Usage: &fantasy.Usage{InputTokens: 1, OutputTokens: 2}})
	b.ReportAllocs()
	for b.Loop() {
		e := NewStreamEncoder(io.Discard, StreamOptions{ID: "x", Usage: true})
		for _, ev := range evs {
			if err := e.Event(ev); err != nil {
				b.Fatal(err)
			}
		}
	}
}
