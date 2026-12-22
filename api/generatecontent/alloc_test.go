//go:build !race

package generatecontent

import (
	"bytes"
	"io"
	"testing"

	"charm.land/fantasy/v2"

	"charm.land/fantasy/v2/internal/benchfixture"
)

// TestAllocBudget enforces the per-delta allocation budget on the long
// recorded stream: SSE framing, chunk decoding and fantasy events.
func TestAllocBudget(t *testing.T) {
	spec := benchfixture.Long(benchfixture.GenerateContent)
	body := spec.Body()
	var r bytes.Reader
	got := benchfixture.AllocsPerDelta(5, spec.Deltas(), func() {
		r.Reset(body)
		if !decodeAll(&r) {
			t.Fatal("stream did not finish")
		}
	})
	t.Logf("%.3f allocs/delta over %d deltas", got, spec.Deltas())
	if got > benchfixture.DeltaAllocBudget {
		t.Errorf("%.3f allocs/delta, budget %.0f", got, benchfixture.DeltaAllocBudget)
	}
}

// serverDeltaAllocBudget is what one streamed delta may allocate in the
// server-side stream encoder: a text, reasoning or tool-argument delta
// costs no allocation in either framing, usage reported or not. Measured
// at 0 (darwin/arm64, go1.27): before, a text delta took 2 in the JSON-array
// framing (the chunk's closure and the separator written as a string) and
// 1 under SSE, plus 1 more per chunk when usage had been reported.
const serverDeltaAllocBudget = 0.0

// TestServerStreamDeltaAllocs holds the server encoder's cost per delta.
func TestServerStreamDeltaAllocs(t *testing.T) {
	for _, sse := range []bool{false, true} {
		for _, usage := range []bool{false, true} {
			for name, delta := range map[string]fantasy.Event{
				"text":      {Kind: fantasy.EventTextDelta, Index: 0, Delta: "hello "},
				"reasoning": {Kind: fantasy.EventReasoningDelta, Index: 1, Delta: "thinking "},
				"arguments": {Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"a":1}`},
			} {
				e := NewStreamEncoder(io.Discard, EncodeOptions{JSONArray: !sse})
				e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "i", Model: "m"}})
				if usage {
					e.Event(fantasy.Event{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 10, OutputTokens: 3}})
				}
				for _, i := range []int{0, 1, 2} {
					kind := fantasy.PartText
					if i == 1 {
						kind = fantasy.PartReasoning
					}
					p := fantasy.Part{Kind: kind}
					if i == 2 {
						p = fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f"}}
					}
					if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: i, Part: &p}); err != nil {
						t.Fatal(err)
					}
				}
				const n = 20
				allocs := testing.AllocsPerRun(200, func() {
					for range n {
						if err := e.Event(delta); err != nil {
							t.Fatal(err)
						}
					}
				}) / n
				if allocs > serverDeltaAllocBudget {
					t.Errorf("%s delta (sse=%v, usage=%v): %.3f allocs per delta, budget %.0f", name, sse, usage, allocs, serverDeltaAllocBudget)
				}
				t.Logf("%-8s sse=%v usage=%v: %.3f allocs/delta", name, sse, usage, allocs)
			}
		}
	}
}
