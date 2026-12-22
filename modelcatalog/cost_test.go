package modelcatalog

import (
	"math"
	"testing"

	"charm.land/catwalk/v3/pkg/catwalk"
	"charm.land/fantasy/v2"
)

func TestCost(t *testing.T) {
	full := catwalk.Pricing{Input: 3, Output: 15, CacheCreate: 3.75, CacheHit: 0.3}
	const m = 1_000_000
	for _, tc := range []struct {
		name string
		p    catwalk.Pricing
		u    fantasy.Usage
		want float64
	}{
		{"nothing", full, fantasy.Usage{}, 0},
		{"fresh", full, fantasy.Usage{InputTokens: 2 * m}, 6},
		{"output includes reasoning", full, fantasy.Usage{OutputTokens: m, ReasoningTokens: m / 2}, 15},
		// All of the input came from the cache: none of it is fresh too.
		{"cache read only", full, fantasy.Usage{InputTokens: m, CacheReadTokens: m}, 0.3},
		{"cache write only", full, fantasy.Usage{InputTokens: m, CacheWriteTokens: m}, 3.75},
		{"all", full, fantasy.Usage{InputTokens: 4 * m, CacheReadTokens: 2 * m, CacheWriteTokens: m, OutputTokens: m}, 3 + 0.6 + 3.75 + 15},
		{"small call", full, fantasy.Usage{InputTokens: 1000, CacheReadTokens: 900, OutputTokens: 10}, (100*3 + 900*0.3 + 10*15) / 1e6},
		{"cache counts above the input", full, fantasy.Usage{InputTokens: 1, CacheReadTokens: m}, 0.3},
		{"cache rates unlisted", catwalk.Pricing{Input: 3, Output: 15}, fantasy.Usage{InputTokens: 3 * m, CacheReadTokens: m, CacheWriteTokens: m}, 9},
		{"no prices", catwalk.Pricing{}, fantasy.Usage{InputTokens: m, CacheReadTokens: m, OutputTokens: m}, 0},
		{"negative counts", full, fantasy.Usage{InputTokens: -m, CacheReadTokens: -m, CacheWriteTokens: -m, OutputTokens: -m}, 0},
		{"negative output", full, fantasy.Usage{InputTokens: m, OutputTokens: -m}, 3},
		{"negative cache counts leave the input", full, fantasy.Usage{InputTokens: m, CacheReadTokens: -m, CacheWriteTokens: -m}, 3},
		{"reported cost is not added", full, fantasy.Usage{InputTokens: m, CostUSD: 100}, 3},
	} {
		if got := Cost(catwalk.Model{Pricing: tc.p}, tc.u); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
