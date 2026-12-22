//go:build !race

package converse

import (
	"io"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// TestServerStreamDeltaAllocs: a text or tool-argument delta of a steady
// stream allocates nothing: the event's JSON and its eventstream message are
// written into buffers the encoder keeps from one event to the next.
func TestServerStreamDeltaAllocs(t *testing.T) {
	for name, tc := range map[string]struct {
		part fantasy.Part
		kind fantasy.EventKind
	}{
		"text":      {fantasy.Part{Kind: fantasy.PartText}, fantasy.EventTextDelta},
		"arguments": {fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f"}}, fantasy.EventToolInputDelta},
	} {
		for _, size := range []int{40, 500} {
			e := NewStreamEncoder(io.Discard, EncodeOptions{})
			delta := fantasy.Event{Kind: tc.kind, Delta: strings.Repeat("x", size)}
			for _, ev := range []fantasy.Event{reviewStart(), {Kind: fantasy.EventPartStart, Part: &tc.part}, delta} {
				if err := e.Event(ev); err != nil {
					t.Fatal(err)
				}
			}
			if got := testing.AllocsPerRun(200, func() { _ = e.Event(delta) }); got != 0 {
				t.Errorf("%s, %d-byte delta: %.1f allocs, want 0", name, size, got)
			}
		}
	}
}
