package agent

import (
	"context"
	"iter"
	"strconv"
	"testing"

	"charm.land/fantasy/v2"
)

// eventsModel replays fixed event lists without allocating per event.
type eventsModel [][]fantasy.Event

func (m eventsModel) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	evs := m[0]
	if len(req.Messages) > 1 {
		evs = m[1]
	}
	return func(yield func(fantasy.Event, error) bool) {
		for _, ev := range evs {
			if !yield(ev, nil) {
				return
			}
		}
	}
}

// BenchmarkStepParallelTools measures one run: a step with ten parallel
// no-op tools, then a final text step.
func BenchmarkStepParallelTools(b *testing.B) {
	var calls []fantasy.ToolCall
	for i := range 10 {
		calls = append(calls, call(strconv.Itoa(i), "noop", `{}`))
	}
	m := eventsModel{turn{calls: calls}.events(), turn{text: "done"}.events()}
	noop := Tool{Name: "noop", Parallel: true, Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		return Result{}, nil
	}}
	a := &Agent{Model: m, Tools: []Tool{noop}, MaxParallel: 10}
	b.ReportAllocs()
	for b.Loop() {
		s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
		for _, err := range a.Run(b.Context(), s) {
			if err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkTextDelta measures forwarding text deltas through Run.
func BenchmarkTextDelta(b *testing.B) {
	const n = 1000
	evs := []fantasy.Event{{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}}, {Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}}}
	for range n {
		evs = append(evs, fantasy.Event{Kind: fantasy.EventTextDelta, Delta: "tok "})
	}
	p := fantasy.TextPart("...")
	evs = append(evs, fantasy.Event{Kind: fantasy.EventPartEnd, Part: &p}, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	a := &Agent{Model: eventsModel{evs}}
	b.ReportAllocs()
	var deltas int
	for b.Loop() {
		s := &State{}
		for ev, err := range a.Run(b.Context(), s) {
			if err != nil {
				b.Fatal(err)
			}
			if _, ok := ev.(TextDelta); ok {
				deltas++
			}
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(deltas), "ns/delta")
}
