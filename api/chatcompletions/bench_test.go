package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// The fixtures mirror crush-bench proto/bench so the numbers compare: a
// Crush-like session of 40 tool turns with 40 KB results, 20 tools.

const benchTurns = 40

var benchSchema = jsontext.Value(`{"type":"object","properties":{"path":{"type":"string","description":"file path"},"offset":{"type":"integer"}},"required":["path"]}`)

func benchResult(i int) string {
	var b strings.Builder
	for b.Len() < 40_000 {
		fmt.Fprintf(&b, "%6d|\tif err := foo(\"%d\", x<y && y>z); err != nil {\n\t\treturn fmt.Errorf(\"bad: %%w\", err)\n\t}\n", b.Len(), i)
	}
	return b.String()
}

func benchRequest() *fantasy.Request {
	r := &fantasy.Request{
		Model:     "m",
		MaxTokens: 4096,
		System:    []fantasy.Part{fantasy.TextPart(strings.Repeat("You are Crush, a coding agent. Follow the rules <rules>& be concise.\n", 300))},
		Messages:  []fantasy.Message{fantasy.User("read all the files")},
	}
	for i := range benchTurns {
		id := fmt.Sprintf("call_%d", i)
		r.Messages = append(r.Messages,
			fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
				fantasy.TextPart("Let me read the next file."),
				fantasy.ToolCallPart(fantasy.ToolCall{ID: id, Name: "view", Input: jsontext.Value(fmt.Sprintf(`{"path":"/src/f%d.go"}`, i))}),
			}},
			fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{
				fantasy.ToolResultPart(fantasy.ToolResult{CallID: id, Name: "view", Parts: []fantasy.Part{fantasy.TextPart(benchResult(i))}}),
			}})
	}
	for i := range 20 {
		r.Tools = append(r.Tools, fantasy.ToolSpec{Name: fmt.Sprintf("tool%d", i), Description: strings.Repeat("Does a thing. ", 40), Schema: benchSchema})
	}
	return r
}

const benchTiny = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"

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
// tiny reply. Comparable to proto/bench BenchmarkEncode_ProtoOAI.
func BenchmarkEncode(b *testing.B) {
	var n int64
	c := &Client{Client: transport.Client{BaseURL: "http://fake/v1", HTTP: &http.Client{Transport: discard{benchTiny, &n}}}}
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
		body, err := Encode(w)
		if err != nil {
			b.Fatal(err)
		}
		size = len(body.Bytes())
		body.Release()
	}
	b.SetBytes(int64(size))
}

const benchDeltas = 5000

func benchLong() string {
	var b strings.Builder
	b.WriteString(`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}` + "\n\n")
	for i := range benchDeltas {
		k := "content"
		if i < benchDeltas/2 {
			k = "reasoning_content"
		}
		fmt.Fprintf(&b, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"%s":" token%d"},"finish_reason":null}]}`+"\n\n", k, i)
	}
	b.WriteString(`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n")
	b.WriteString(`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5000,"total_tokens":5010}}` + "\n\ndata: [DONE]\n\n")
	return b.String()
}

// BenchmarkParse is a full Stream call over a 5k-delta reply. Comparable
// to proto/bench BenchmarkParse_ProtoOAI.
func BenchmarkParse(b *testing.B) {
	c := &Client{Client: transport.Client{BaseURL: "http://fake/v1", HTTP: &http.Client{Transport: discard{body: benchLong()}}}}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c.Stream(b.Context(), req))
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchDeltas, "ns/delta")
}

// BenchmarkParseCollect adds Collect, i.e. what fantasy.Generate costs.
func BenchmarkParseCollect(b *testing.B) {
	c := &Client{Client: transport.Client{BaseURL: "http://fake/v1", HTTP: &http.Client{Transport: discard{body: benchLong()}}}}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := fantasy.Generate(b.Context(), c, req); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchDeltas, "ns/delta")
}

// BenchmarkDecodeChunk is the per-chunk decoder alone.
func BenchmarkDecodeChunk(b *testing.B) {
	data := []byte(`{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":" token1"},"finish_reason":null}]}`)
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
	body := []byte(benchLong())
	b.ReportAllocs()
	for b.Loop() {
		for _, err := range Events(sse.NewReader(bytes.NewReader(body)), "m", nil) {
			if err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchDeltas, "ns/delta")
}

// BenchmarkQuote compares the request string escaper with jsontext's on a
// 40 KB tool result, so the ratio holds even on a loaded machine.
func BenchmarkQuote(b *testing.B) {
	s := benchResult(1)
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

// BenchmarkEventsTags is BenchmarkEvents with ReasoningTags on: the same
// deltas, with reasoning wrapped per chunk as Bedrock's gpt-oss sends it.
func BenchmarkEventsTags(b *testing.B) {
	var buf strings.Builder
	for i := range benchDeltas {
		d := fmt.Sprintf(" token%d", i)
		if i < benchDeltas/2 {
			d = "<reasoning>" + d + "</reasoning>"
		}
		fmt.Fprintf(&buf, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":%q},"finish_reason":null}]}`+"\n\n", d)
	}
	buf.WriteString(`data: {"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n")
	body := []byte(buf.String())
	tags := &Tags{Open: "<reasoning>", Close: "</reasoning>"}
	b.ReportAllocs()
	for b.Loop() {
		s := newStream("m", nil, func(_ fantasy.Event, err error) bool {
			if err != nil {
				b.Fatal(err)
			}
			return true
		})
		s.tags = newTagSplitter(tags)
		s.run(sse.NewReader(bytes.NewReader(body)), nil, nil)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchDeltas, "ns/delta")
}
