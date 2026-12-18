//go:build !race

package converse

import (
	"testing"

	"charm.land/fantasy/v2/internal/benchfixture"
)

// TestAllocBudget enforces the per-delta allocation budget on the long
// recorded stream: payload decoding and fantasy events. The eventstream
// framing is budgeted in adapters/bedrock.
func TestAllocBudget(t *testing.T) {
	src, deltas := longSource()
	got := benchfixture.AllocsPerDelta(5, deltas, func() {
		if !runSource(src) {
			t.Fatal("stream did not finish")
		}
	})
	t.Logf("%.3f allocs/delta over %d deltas", got, deltas)
	if got > benchfixture.DeltaAllocBudget {
		t.Errorf("%.3f allocs/delta, budget %.0f", got, benchfixture.DeltaAllocBudget)
	}
}
