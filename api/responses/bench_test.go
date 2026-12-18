package responses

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

// The fixtures match api/messages' so numbers compare across packages.
const benchTurns = 40

func benchResult(i int) string {
	var b strings.Builder
	for b.Len() < 40_000 {
		fmt.Fprintf(&b, "%6d|\tif err := foo(\"%d\", x<y && y>z); err != nil {\n\t\treturn fmt.Errorf(\"bad: %%w\", err)\n\t}\n", b.Len(), i)
	}
	return b.String()
}

func benchRequest() *fantasy.Request {
	r := &fantasy.Request{Model: "m", MaxTokens: 4096, System: []fantasy.Part{fantasy.TextPart(strings.Repeat("You are Crush, a coding agent. Follow the rules <rules>& be concise.\n", 300))},
		Messages: []fantasy.Message{fantasy.User("read all the files")}}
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

const benchDeltas = 5000

func benchLong() string {
	var b strings.Builder
	w := func(s string) { b.WriteString("event: x\ndata: " + s + "\n\n") }
	w(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","model":"m","status":"in_progress","output":[],"usage":null}}`)
	w(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_1","type":"reasoning","encrypted_content":"","summary":[]}}`)
	w(`{"type":"response.reasoning_summary_part.added","sequence_number":2,"item_id":"rs_1","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`)
	for i := range benchDeltas / 2 {
		w(fmt.Sprintf(`{"type":"response.reasoning_summary_text.delta","delta":" token%d","item_id":"rs_1","obfuscation":"abcdef","output_index":0,"sequence_number":%d,"summary_index":0}`, i, i+3))
	}
	w(`{"type":"response.output_item.done","sequence_number":3000,"output_index":0,"item":{"id":"rs_1","type":"reasoning","encrypted_content":"gAAAAB` + strings.Repeat("x", 1000) + `","summary":[{"type":"summary_text","text":"..."}]}}`)
	w(`{"type":"response.output_item.added","sequence_number":3001,"output_index":1,"item":{"id":"msg_1","type":"message","status":"in_progress","content":[],"role":"assistant"}}`)
	for i := range benchDeltas / 2 {
		w(fmt.Sprintf(`{"type":"response.output_text.delta","content_index":0,"delta":" token%d","item_id":"msg_1","logprobs":[],"obfuscation":"abcdef","output_index":1,"sequence_number":%d}`, i, i+3002))
	}
	w(`{"type":"response.output_item.done","sequence_number":6000,"output_index":1,"item":{"id":"msg_1","type":"message","status":"completed","content":[{"type":"output_text","annotations":[],"text":"..."}],"role":"assistant"}}`)
	w(`{"type":"response.completed","sequence_number":6001,"response":{"id":"resp_1","object":"response","model":"m","status":"completed","output":[],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5000,"output_tokens_details":{"reasoning_tokens":2500},"total_tokens":5010}}}`)
	return b.String()
}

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
		body, release, err := Encode(w)
		if err != nil {
			b.Fatal(err)
		}
		n = len(body)
		release()
	}
	b.ReportMetric(float64(n), "body-bytes")
}

// BenchmarkStreamParse is the whole client path over 5000 deltas.
func BenchmarkStreamParse(b *testing.B) {
	c := &Client{Client: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{body: benchLong()}}}}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
	b.ReportAllocs()
	for b.Loop() {
		for _, err := range c.Stream(b.Context(), req) {
			if err != nil {
				b.Fatal(err)
			}
		}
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
	b.ReportMetric(float64(testing.AllocsPerRun(1, func() {
		r.Reset(body)
		s := &stream{model: "m"}
		s.run(sse.NewReader(&r), func(fantasy.Event, error) bool { return true })
	}))/benchDeltas, "allocs/delta")
}
