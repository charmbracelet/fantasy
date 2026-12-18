//go:build !race

package generatecontent

import (
	"bytes"
	"testing"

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
