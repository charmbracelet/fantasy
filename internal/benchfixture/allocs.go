package benchfixture

import (
	"runtime"
	"runtime/debug"
)

// DeltaAllocBudget is the most heap allocations a parser may make per
// streamed delta, amortized over Long.
const DeltaAllocBudget = 2.0

// AllocsPerDelta runs f (which parses a stream of deltas deltas) runs
// times after one warm-up and returns the mean allocations per delta.
// Like testing.AllocsPerRun it pins GOMAXPROCS to 1; it also turns the GC
// off so a collection cannot empty a sync.Pool between runs and make the
// count depend on timing.
func AllocsPerDelta(runs, deltas int, f func()) float64 {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	f()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		f()
	}
	runtime.ReadMemStats(&after)
	return float64(after.Mallocs-before.Mallocs) / float64(runs) / float64(deltas)
}
