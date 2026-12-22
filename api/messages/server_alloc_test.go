//go:build !race

package messages

import (
	"io"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// TestServerStreamDeltaAllocs: a text delta of a steady stream allocates
// nothing: the event's JSON and its SSE framing are written into buffers
// the encoder keeps from one event to the next.
func TestServerStreamDeltaAllocs(t *testing.T) {
	for _, size := range []int{40, 500} {
		e := NewStreamEncoder(io.Discard, EncodeOptions{Model: "m"})
		if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
			t.Fatal(err)
		}
		delta := fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: strings.Repeat("x", size)}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 64; i++ { // the first deltas grow the buffers
			if err := e.Event(delta); err != nil {
				t.Fatal(err)
			}
		}
		if got := testing.AllocsPerRun(200, func() { _ = e.Event(delta) }); got != 0 {
			t.Errorf("%d-byte delta: %.1f allocs, want 0", size, got)
		}
	}
}
