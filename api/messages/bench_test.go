package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// The fixtures match proto/bench so numbers compare with
// proto/raw/bench-encode-parse.txt.
const benchTurns = 40

func benchResult(i int) string {
	var b strings.Builder
	for b.Len() < 40_000 {
		fmt.Fprintf(&b, "%6d|\tif err := foo(\"%d\", x<y && y>z); err != nil {\n\t\treturn fmt.Errorf(\"bad: %%w\", err)\n\t}\n", b.Len(), i)
	}
	return b.String()
}

func benchRequest() *fantasy.Request {
	sys := fantasy.TextPart(strings.Repeat("You are Crush, a coding agent. Follow the rules <rules>& be concise.\n", 300))
	sys.Cache = &fantasy.CacheHint{}
	r := &fantasy.Request{Model: "m", MaxTokens: 4096, System: []fantasy.Part{sys}, Messages: []fantasy.Message{fantasy.User("read all the files")}}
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
	schema := jsontext.Value(`{"type":"object","properties":{"path":{"type":"string","description":"file path"},"offset":{"type":"integer"}},"required":["path"]}`)
	for i := range 20 {
		r.Tools = append(r.Tools, fantasy.ToolSpec{Name: fmt.Sprintf("tool%d", i), Description: strings.Repeat("Does a thing. ", 40), Schema: schema})
	}
	return r
}

const benchTiny = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

const benchDeltas = 5000

func benchLong() string {
	var b strings.Builder
	b.WriteString("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
	b.WriteString("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\",\"signature\":\"\"}}\n\n")
	for i := range benchDeltas / 2 {
		fmt.Fprintf(&b, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\" token%d\"}}\n\n", i)
	}
	b.WriteString("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"c2ln\"}}\n\n")
	b.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
	b.WriteString("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
	for i := range benchDeltas / 2 {
		fmt.Fprintf(&b, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\" token%d\"}}\n\n", i)
	}
	b.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
	b.WriteString("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5000}}\n\n")
	b.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	return b.String()
}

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
		w, err := NewRequest(req)
		if err != nil {
			b.Fatal(err)
		}
		body, release, err := Encode(w)
		if err != nil {
			b.Fatal(err)
		}
		n = len(body)
		release()
	}
	b.ReportMetric(float64(n), "body-bytes")
}

// BenchmarkStreamEncode is the whole client path, as proto's Encode_ProtoAnt.
func BenchmarkStreamEncode(b *testing.B) {
	var n int64
	c := &Client{Client: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{benchTiny, &n}}, Auth: transport.Header("x-api-key", "x")}}
	req := benchRequest()
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c, req)
	}
	b.ReportMetric(float64(n), "body-bytes")
}

// BenchmarkStreamParse is the whole client path over 5000 deltas, as
// proto's Parse_ProtoAnt.
func BenchmarkStreamParse(b *testing.B) {
	c := &Client{Client: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{body: benchLong()}}}}
	req := &fantasy.Request{Model: "m", MaxTokens: 10, Messages: []fantasy.Message{fantasy.User("hi")}}
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c, req)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchDeltas, "ns/delta")
}

// BenchmarkDecode is the decoder alone: SSE framing to fantasy events.
func BenchmarkDecode(b *testing.B) {
	body := []byte(benchLong())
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
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchDeltas, "ns/delta")
}
