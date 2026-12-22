package messages

import (
	"io"
	"runtime"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// BenchmarkServerStreamEncode is the server-side stream encoder alone, on a
// stream of same-size text deltas: 40 bytes is a short token, 500 a long
// tool argument. The metrics are per delta, over deltas alone: the message
// start and stop and the block's start and end are outside the measurement.
func BenchmarkServerStreamEncode(b *testing.B) {
	for _, size := range []int{40, 500} {
		name := "40B"
		if size > 40 {
			name = "500B"
		}
		b.Run(name, func(b *testing.B) { benchServerDeltas(b, size) })
	}
}

func benchServerDeltas(b *testing.B, size int) {
	payload := strings.Repeat("x", size)
	// warm returns an encoder with an open text block whose buffers have
	// settled: a steady stream, not the first deltas that grow them.
	warm := func() *StreamEncoder {
		e := NewStreamEncoder(io.Discard, EncodeOptions{Model: "m"})
		_ = e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "m"}})
		_ = e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}})
		for i := 0; i < 64; i++ {
			_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: payload})
		}
		return e
	}
	e := warm()
	// allocs/delta and B/delta over 2000 deltas, measured outside the timed
	// loop; the warm-up already made e.buf and the SSE writer's buffer big.
	const n = 2000
	allocs := testing.AllocsPerRun(n, func() {
		_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: payload})
	})
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < n; i++ {
		_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: payload})
	}
	runtime.ReadMemStats(&after)
	b.ReportMetric(allocs, "allocs/delta")
	b.ReportMetric(float64(after.TotalAlloc-before.TotalAlloc)/n, "B/delta")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: payload})
	}
	// ResetTimer deleted metrics reported before the loop: report after it.
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N), "ns/delta")
	b.ReportMetric(allocs, "allocs/delta")
	b.ReportMetric(float64(after.TotalAlloc-before.TotalAlloc)/n, "B/delta")
}
