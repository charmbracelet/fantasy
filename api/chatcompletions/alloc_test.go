//go:build !race

package chatcompletions

import (
	"bytes"
	"testing"

	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/sse"
)

// TestAllocBudget enforces the per-delta allocation budget on the long
// recorded stream: SSE framing, chunk decoding and events.
func TestAllocBudget(t *testing.T) {
	for name, spec := range map[string]benchfixture.Spec{
		"long": benchfixture.Long(benchfixture.ChatCompletions),
		"step": benchfixture.Step(benchfixture.ChatCompletions, 1),
	} {
		body := spec.Body()
		var r bytes.Reader
		got := benchfixture.AllocsPerDelta(5, spec.Deltas(), func() {
			r.Reset(body)
			for _, err := range events(sse.NewReader(&r), "m", nil, false) {
				if err != nil {
					t.Fatal(err)
				}
			}
		})
		t.Logf("%s: %.3f allocs/delta over %d deltas", name, got, spec.Deltas())
		if name == "long" && got > benchfixture.DeltaAllocBudget {
			t.Errorf("%s: %.3f allocs/delta, budget %.0f", name, got, benchfixture.DeltaAllocBudget)
		}
	}
}
