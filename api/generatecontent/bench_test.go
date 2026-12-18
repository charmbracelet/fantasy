package generatecontent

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

// The fixtures match api/messages so numbers compare across APIs.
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
	r := &fantasy.Request{Model: "gemini-3-flash", MaxTokens: 4096, System: []fantasy.Part{sys}, Messages: []fantasy.Message{fantasy.User("read all the files")}}
	sig := fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: bytes.Repeat([]byte{0xa5, 0x17}, 200), Producer: "generatecontent:gemini-3-flash"}}
	for i := range benchTurns {
		id := fmt.Sprintf("call_%d", i)
		r.Messages = append(r.Messages,
			fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
				fantasy.TextPart("Let me read the next file."), sig,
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

const benchTiny = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":1,\"candidatesTokenCount\":1,\"totalTokenCount\":2},\"modelVersion\":\"m\",\"responseId\":\"r\"}\r\n\r\n"

const benchDeltas = 5000

// benchLong is a live-shaped stream: one chunk per delta, each repeating
// role, index, usage, modelVersion and responseId.
func benchLong() string {
	var b strings.Builder
	for i := range benchDeltas {
		thought := ""
		if i < benchDeltas/2 {
			thought = `,"thought":true`
		}
		fmt.Fprintf(&b, "data: {\"candidates\": [{\"content\": {\"parts\": [{\"text\": \" token%d\"%s}],\"role\": \"model\"},\"index\": 0}],\"usageMetadata\": {\"promptTokenCount\": 10,\"candidatesTokenCount\": %d,\"totalTokenCount\": %d,\"promptTokensDetails\": [{\"modality\": \"TEXT\",\"tokenCount\": 10}]},\"modelVersion\": \"gemini-3-flash\",\"responseId\": \"yACzaZiFOp3Uz7IP577z4Qk\"}\r\n\r\n", i, thought, i, i+10)
	}
	b.WriteString("data: {\"candidates\": [{\"content\": {\"parts\": [{\"text\": \"\",\"thoughtSignature\": \"c2lnbmF0dXJl\"}],\"role\": \"model\"},\"finishReason\": \"STOP\",\"index\": 0}],\"usageMetadata\": {\"promptTokenCount\": 10,\"candidatesTokenCount\": 5000,\"totalTokenCount\": 5010},\"modelVersion\": \"gemini-3-flash\",\"responseId\": \"yACzaZiFOp3Uz7IP577z4Qk\"}\r\n\r\n")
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

// BenchmarkStreamEncode is the whole client path for a large request.
func BenchmarkStreamEncode(b *testing.B) {
	var n int64
	c := &Client{Client: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{benchTiny, &n}}, Auth: transport.Header("x-goog-api-key", "x")}}
	req := benchRequest()
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c, req)
	}
	b.ReportMetric(float64(n), "body-bytes")
}

// BenchmarkStreamParse is the whole client path over 5000 deltas.
func BenchmarkStreamParse(b *testing.B) {
	c := &Client{Client: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{body: benchLong()}}}}
	req := &fantasy.Request{Model: "gemini-3-flash", Messages: []fantasy.Message{fantasy.User("hi")}}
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
		s := newStream("gemini-3-flash", nil)
		ok := false
		s.run(sse.NewReader(&r), func(ev fantasy.Event, err error) bool {
			if err != nil {
				b.Fatal(err)
			}
			ok = ok || ev.Kind == fantasy.EventFinish
			return true
		})
		if !ok {
			b.Fatal("no finish")
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchDeltas, "ns/delta")
}
