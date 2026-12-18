// Package session runs one library through an agent loop in its own
// process (cmd/session/<lib>), so memory numbers belong to that library
// alone: each binary links exactly one adapter.
package session

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"runtime/metrics"
	"sync/atomic"
	"syscall"
	"time"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

func maxRSS() int64 {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	if runtime.GOOS == "darwin" {
		return int64(ru.Maxrss) // bytes
	}
	return int64(ru.Maxrss) * 1024 // KiB elsewhere
}

// heapSampler records the peak of heap in use (objects plus unused span
// space, i.e. MemStats.HeapInuse) every millisecond, without stopping
// the world.
func heapSampler() (stop func() uint64) {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/heap/unused:bytes"}}
	var peak atomic.Uint64
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(time.Millisecond)
		defer t.Stop()
		for {
			metrics.Read(s)
			if v := s[0].Value.Uint64() + s[1].Value.Uint64(); v > peak.Load() {
				peak.Store(v)
			}
			select {
			case <-done:
				return
			case <-t.C:
			}
		}
	}()
	return func() uint64 { close(done); <-finished; return peak.Load() }
}

// Stats is what a session binary prints as JSON.
type Stats struct {
	// BytesAllocated is cumulative (runtime TotalAlloc), not live memory.
	BytesAllocated, Mallocs, NumGC uint64
	// PeakHeapInuse is the most heap in use at any 1 ms sample.
	PeakHeapInuse uint64
	// StartRSS and PeakRSS are getrusage max RSS before and after the loop.
	StartRSS, PeakRSS int64
	Seconds           float64
}

type flags struct {
	url   string
	steps int
}

func parse() flags {
	var f flags
	flag.StringVar(&f.url, "url", "", "server root (cmd/report starts one per API)")
	flag.IntVar(&f.steps, "steps", 30, "agent steps")
	flag.Parse()
	if f.url == "" {
		fmt.Fprintln(os.Stderr, "-url is required")
		os.Exit(2)
	}
	return f
}

// prepare builds the app-side data before the baseline: the base
// conversation and every tool result.
func prepare(steps int) (*bf.Conv, []string) {
	results := make([]string, steps)
	for i := range results {
		results[i] = bf.FileBody(i)
	}
	conv := bf.Base()
	conv.Messages = append(make([]bf.Msg, 0, 1+2*steps), conv.Messages...)
	return conv, results
}

type measure struct {
	before   runtime.MemStats
	startRSS int64
	t0       time.Time
	stopHeap func() uint64
}

func begin() *measure {
	runtime.GC()
	m := &measure{}
	runtime.ReadMemStats(&m.before)
	m.startRSS = maxRSS()
	m.stopHeap = heapSampler()
	m.t0 = time.Now()
	return m
}

func (m *measure) end() {
	secs := time.Since(m.t0).Seconds()
	peakHeap := m.stopHeap()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	json.NewEncoder(os.Stdout).Encode(Stats{
		BytesAllocated: after.TotalAlloc - m.before.TotalAlloc,
		Mallocs:        after.Mallocs - m.before.Mallocs,
		NumGC:          uint64(after.NumGC - m.before.NumGC),
		PeakHeapInuse:  peakHeap,
		StartRSS:       m.startRSS,
		PeakRSS:        maxRSS(),
		Seconds:        secs,
	})
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	os.Exit(1)
}

// Main runs l for -steps steps: each step converts the growing history
// (tools converted once, before the baseline), streams a reply with
// recorded text deltas and one view call, and appends the call and a
// 40 KB result.
func Main(l libs.Lib) {
	f := parse()
	conv, results := prepare(f.steps)
	c := l.New(f.url, &http.Client{})
	tools := c.Tools(conv.Tools)
	m := begin()
	for i := range f.steps {
		res, err := c.Send(context.Background(), c.Build(conv, tools), nil)
		if err != nil {
			fail("%s step %d: %v", l.Key(), i, err)
		}
		if len(res.Calls) != 1 || res.Text == "" {
			fail("%s step %d: got %d calls, %d bytes of text", l.Key(), i, len(res.Calls), len(res.Text))
		}
		conv.AddStep(res.Text, res.Calls[0], results[i])
	}
	m.end()
}

// MainAgent runs the library's own agent loop for -steps tool calls.
func MainAgent(a libs.AgentLib) {
	f := parse()
	conv, results := prepare(f.steps)
	r := a.New(f.url, &http.Client{})
	m := begin()
	if err := r.Run(context.Background(), conv, f.steps, func(i int) string { return results[i%len(results)] }); err != nil {
		fail("%s: %v", a.Name, err)
	}
	m.end()
}
