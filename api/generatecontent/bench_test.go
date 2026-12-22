package generatecontent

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
// and with benchmarks/: a ~1.8 MB request of real Go source (here with a
// thought signature per assistant turn, as Gemini 3 requires) and a long
// stream tiled from recorded generateContent chunks.

const benchModel = "gemini-3-flash"

func benchRequest() *fantasy.Request {
	r := benchfixture.Request(benchfixture.Big())
	r.Model = benchModel
	sig := fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: bytes.Repeat([]byte{0xa5, 0x17}, 200), Producer: "generatecontent:" + benchModel}}
	for i := range r.Messages {
		if m := &r.Messages[i]; m.Role == fantasy.RoleAssistant {
			m.Parts = append([]fantasy.Part{m.Parts[0], sig}, m.Parts[1:]...)
		}
	}
	return r
}

func benchLong() benchfixture.Spec { return benchfixture.Long(benchfixture.GenerateContent) }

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

// BenchmarkStreamEncode is the whole client path for a large request.
func BenchmarkStreamEncode(b *testing.B) {
	var n int64
	tiny := string(benchfixture.Tiny(benchfixture.GenerateContent).Body())
	c := &Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{tiny, &n}}, Auth: transport.Header("x-goog-api-key", "x")}}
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
	req := &fantasy.Request{Model: benchModel, Messages: []fantasy.Message{fantasy.User("hi")}}
	// Gemini deltas are whole sentences (~300 bytes, against 6-9 for the
	// other APIs), so ns/delta alone overstates its cost; MB/s compares.
	b.SetBytes(int64(len(spec.Body())))
	b.ReportAllocs()
	for b.Loop() {
		drain(b, c, req)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}

// BenchmarkStreamParseCaptureExtra is BenchmarkStreamParse with
// Request.CaptureExtra on: the cost of copying unmodeled response members
// into ResponseInfo.Extra.
func BenchmarkStreamParseCaptureExtra(b *testing.B) {
	spec := benchLong()
	c := &Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: discard{body: string(spec.Body())}}}}
	req := &fantasy.Request{Model: benchModel, Messages: []fantasy.Message{fantasy.User("hi")}, CaptureExtra: true}
	b.SetBytes(int64(len(spec.Body())))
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
		if !decodeAll(&r) {
			b.Fatal("no finish")
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
}

// BenchmarkServerStreamDelta is one delta through the server-side stream
// encoder, per kind of delta and framing, with and without usage reported.
func BenchmarkServerStreamDelta(b *testing.B) {
	for _, kind := range []string{"text", "reasoning", "arguments"} {
		for _, sse := range []bool{false, true} {
			for _, usage := range []bool{false, true} {
				name := kind + "/sse=" + map[bool]string{false: "0", true: "1"}[sse] + "/usage=" + map[bool]string{false: "0", true: "1"}[usage]
				b.Run(name, func(b *testing.B) {
					e := NewStreamEncoder(io.Discard, EncodeOptions{JSONArray: !sse})
					e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "i", Model: "m"}})
					if usage {
						e.Event(fantasy.Event{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 10, OutputTokens: 3}})
					}
					for i := 0; i < 3; i++ {
						p := fantasy.Part{Kind: fantasy.PartText}
						if i == 1 {
							p.Kind = fantasy.PartReasoning
						} else if i == 2 {
							p = fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f"}}
						}
						if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: i, Part: &p}); err != nil {
							b.Fatal(err)
						}
					}
					var delta fantasy.Event
					switch kind {
					case "text":
						delta = fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "hello "}
					case "reasoning":
						delta = fantasy.Event{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: "thinking "}
					default:
						delta = fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"a":1}`}
					}
					b.ReportAllocs()
					b.ResetTimer()
					for b.Loop() {
						if err := e.Event(delta); err != nil {
							b.Fatal(err)
						}
					}
					b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N), "ns/delta")
				})
			}
		}
	}
}

// decodeAll runs the stream machine over r and reports whether it finished
// without error.
func decodeAll(r io.Reader) bool {
	s := newStream(benchModel, nil, false)
	ok := false
	s.run(sse.NewReader(r), func(ev fantasy.Event, err error) bool {
		if err != nil {
			return false
		}
		ok = ok || ev.Kind == fantasy.EventFinish
		return true
	})
	return ok
}
