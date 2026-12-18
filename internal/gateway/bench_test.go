package gateway

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

// OpenRouter-shaped chunks, as recorded: a reasoning delta carries the text
// twice (reasoning and reasoning_details), plus provider and
// native_finish_reason members the base decoder does not model.
const (
	benchReasoning = `{"id":"gen-1777319950-BX6MCZRmFqpAw5lUPuhg","object":"chat.completion.chunk","created":1777319950,"model":"anthropic/claude-4.5-haiku-20251001","provider":"Amazon Bedrock","choices":[{"index":0,"delta":{"content":"","role":"assistant","reasoning":" weather information in Florence, Italy. I","reasoning_details":[{"type":"reasoning.text","text":" weather information in Florence, Italy. I","format":"anthropic-claude-v1","index":0}]},"finish_reason":null,"native_finish_reason":null}]}`
	benchText      = `{"id":"gen-1777319952-fbyZefNGWUrY0N3vwtxP","object":"chat.completion.chunk","created":1777319952,"model":"anthropic/claude-4.5-haiku-20251001","provider":"Amazon Bedrock","choices":[{"index":0,"delta":{"content":" is quite","role":"assistant"},"finish_reason":null,"native_finish_reason":null}]}`
)

// BenchmarkDecodeDelta is the chunk decoder alone, without the gateway hook
// (reasoning_details skipped) and with it.
func BenchmarkDecodeDelta(b *testing.B) {
	for _, chunk := range []struct{ name, data string }{{"reasoning", benchReasoning}, {"text", benchText}} {
		for _, hooked := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/hook=%v", chunk.name, hooked), func(b *testing.B) {
				var d chatcompletions.ChunkDecoder
				if hooked {
					d.Member = NewDecoder("openrouter", "anthropic/claude-haiku-4.5").Member
				}
				var c chatcompletions.Chunk
				data := []byte(chunk.data)
				b.ReportAllocs()
				for b.Loop() {
					if err := d.Decode(data, &c); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

type benchRT string

func (s benchRT) RoundTrip(r *http.Request) (*http.Response, error) {
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(string(s))), Request: r}, nil
}

const benchDeltas = 5000

// BenchmarkStream is a whole Stream over 2.5k reasoning and 2.5k text
// deltas in OpenRouter's shape, through a plain client and one with the
// gateway hooks.
func BenchmarkStream(b *testing.B) {
	var body strings.Builder
	for i := range benchDeltas {
		c := benchText
		if i < benchDeltas/2 {
			c = benchReasoning
		}
		body.WriteString("data: " + c + "\n\n")
	}
	body.WriteString(`data: {"id":"g","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":5,"total_tokens":10,"cost":0.001}}` + "\n\ndata: [DONE]\n\n")
	for _, hooked := range []bool{false, true} {
		b.Run(fmt.Sprintf("hook=%v", hooked), func(b *testing.B) {
			c := &chatcompletions.Client{Client: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: benchRT(body.String())}}}
			if hooked {
				c.Adapter.Hooks = func(req *fantasy.Request) chatcompletions.Hooks { return Hooks("openrouter", req, nil) }
			}
			req := &fantasy.Request{Model: "anthropic/claude-haiku-4.5", Messages: []fantasy.Message{fantasy.User("hi")}}
			b.ReportAllocs()
			for b.Loop() {
				for _, err := range c.Stream(b.Context(), req) {
					if err != nil {
						b.Fatal(err)
					}
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchDeltas, "ns/delta")
		})
	}
}
