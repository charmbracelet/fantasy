package converse

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// The request fixture matches api/messages' so numbers compare.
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
	r := &fantasy.Request{Model: "us.anthropic.claude-haiku-4-5", MaxTokens: 4096, System: []fantasy.Part{sys}, Messages: []fantasy.Message{fantasy.User("read all the files")}}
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

const benchDeltas = 5000

func benchEvents() []ev {
	evs := []ev{evStart}
	for i := range benchDeltas / 2 {
		evs = append(evs, ev{EventContentBlockDelta, fmt.Sprintf(`{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":" token%d"}},"p":"abcdefghijklmnopqrstuvw"}`, i)})
	}
	evs = append(evs, ev{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"reasoningContent":{"signature":"c2ln"}},"p":"abc"}`},
		ev{EventContentBlockStop, `{"contentBlockIndex":0,"p":"abc"}`})
	for i := range benchDeltas / 2 {
		evs = append(evs, ev{EventContentBlockDelta, fmt.Sprintf(`{"contentBlockIndex":1,"delta":{"text":" token%d"},"p":"abcdefghijklmnopqrstuvw"}`, i)})
	}
	return append(evs, ev{EventContentBlockStop, `{"contentBlockIndex":1}`}, ev{EventMessageStop, `{"stopReason":"end_turn"}`}, evMeta)
}

// byteSource replays pre-built events without allocating per event.
type byteSource struct {
	typ, data [][]byte
	i         int
}

func (s *byteSource) Next() bool    { s.i++; return s.i <= len(s.typ) }
func (s *byteSource) Event() []byte { return s.typ[s.i-1] }
func (s *byteSource) Data() []byte  { return s.data[s.i-1] }
func (s *byteSource) Err() error    { return nil }

// BenchmarkDecode is payload decoding and the event machine, without
// eventstream framing (adapters/bedrock benchmarks the whole path).
func BenchmarkDecode(b *testing.B) {
	src := &byteSource{}
	for _, e := range benchEvents() {
		src.typ = append(src.typ, []byte(e.typ))
		src.data = append(src.data, []byte(e.data))
	}
	b.ReportAllocs()
	for b.Loop() {
		src.i = 0
		s := &stream{model: "m"}
		done := false
		s.run(src, func(e fantasy.Event, err error) bool {
			if err != nil {
				b.Fatal(err)
			}
			done = done || e.Kind == fantasy.EventFinish
			return true
		})
		if !done {
			b.Fatal("no finish")
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchDeltas, "ns/delta")
}
