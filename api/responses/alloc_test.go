//go:build !race

package responses

import (
	"bytes"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/sse"
)

// TestAllocBudget enforces the per-delta allocation budget on the long
// recorded stream: SSE framing, event decoding and fantasy events.
func TestAllocBudget(t *testing.T) {
	spec := benchfixture.Long(benchfixture.Responses)
	body := spec.Body()
	var r bytes.Reader
	got := benchfixture.AllocsPerDelta(5, spec.Deltas(), func() {
		r.Reset(body)
		s := &stream{model: "m"}
		s.run(sse.NewReader(&r), func(fantasy.Event, error) bool { return true })
		if !s.done {
			t.Fatal(s.err)
		}
	})
	t.Logf("%.3f allocs/delta over %d deltas", got, spec.Deltas())
	if got > benchfixture.DeltaAllocBudget {
		t.Errorf("%.3f allocs/delta, budget %.0f", got, benchfixture.DeltaAllocBudget)
	}
}
