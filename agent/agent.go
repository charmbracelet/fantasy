// Package agent runs the tool loop on top of a fantasy.Model: stream a
// step, run the tool calls it asked for, repeat until the model stops.
//
// Tools are plain structs with middleware; approval happens before
// dispatch (Policy) or inside a tool (Confirm); State is plain data that
// can be persisted and resumed. Run is built from Step, RunTools and
// State.Apply, which are exported for apps that drive their own loop.
package agent

import (
	"context"
	"iter"
	"slices"

	"charm.land/fantasy/v2"
)

// Agent holds what stays fixed across steps. Change any field between
// steps (at StepDone), never during one.
type Agent struct {
	Model fantasy.Model
	// Request is the base of every model call. Messages come from State;
	// the specs of Tools are appended to Request.Tools. A required or named
	// ToolChoice applies until the model emits a tool call in the current
	// turn (since the last user message); later steps use auto, unless
	// KeepToolChoice is set. NextRequest returns the request a step sends.
	// Unless Request.EncodeCache is set, each State keeps its own, so a
	// step encodes only the history the last step did not send.
	Request fantasy.Request
	Tools   []Tool
	// Repair, when set, may fix a call with Invalid input or an unknown
	// tool name, once, before Policy and in the call's goroutine. The fix
	// keeps the call's ID, must name a tool and carry a JSON object, and
	// replaces the call in history; otherwise the original error stands.
	// Calls from a truncated response are never repaired.
	Repair func(ctx context.Context, call fantasy.ToolCall, err error) (fantasy.ToolCall, bool)
	// Policy decides each call before it runs, in the call's goroutine.
	Policy func(ctx context.Context, call fantasy.ToolCall) Decision
	// Confirm backs agent.Confirm inside tools, in the tool's goroutine.
	// When nil, a confirmer from the context (WithConfirmer, or an outer
	// agent running this one inside a tool) is used; with neither,
	// agent.Confirm denies.
	Confirm func(ctx context.Context, call fantasy.ToolCall, request any) error
	// MaxParallel caps concurrent parallel tool calls; zero means 5.
	MaxParallel int
	// KeepToolChoice forces a required or named ToolChoice on every step.
	// Pair it with a tool that halts (ErrHalt), or Run never ends.
	KeepToolChoice bool
}

// Run drives steps until the model stops calling tools, a call stays
// pending, a tool halts, ctx ends, or the caller breaks. Each step yields
// ResponseStart, ToolInputStart and the deltas, ResponseDone, the tool
// events, then
// StepDone. Breaking or canceling answers every outstanding call as
// canceled. Calls still pending when Run starts go through RunTools (and
// Policy) again first.
//
// A model error ends Run with nothing of that response committed (see
// Step); State.Usage still counts the attempt. Retrying is the caller's
// call: run again on the same State, or put fantasy.WithRetry on the
// Model, which retries only before output.
func (a *Agent) Run(ctx context.Context, s *State) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		stopped := false
		emit := func(e Event) bool {
			if !stopped && !yield(e, nil) {
				stopped = true
			}
			return !stopped
		}
		var resp *fantasy.Response
		for {
			if len(s.Pending) > 0 {
				b := a.RunTools(ctx, s.Pending, emit)
				err := s.Apply(b)
				if stopped {
					return
				}
				if err != nil {
					yield(nil, err)
					return
				}
				if !yield(StepDone{Response: resp, Pending: slices.Clone(s.Pending)}, nil) {
					return
				}
				if err := ctx.Err(); err != nil {
					yield(nil, err)
					return
				}
				if b.Halt || len(s.Pending) > 0 {
					return
				}
			} else if resp != nil {
				yield(StepDone{Response: resp}, nil)
				return
			}
			rd, err := a.Step(ctx, s, emit)
			if stopped {
				return
			}
			if err != nil {
				yield(nil, err)
				return
			}
			resp = rd.Response
			if !emit(rd) {
				_ = s.cancelPending()
				return
			}
			for _, d := range rd.Rejected {
				if !emit(ToolStart{Call: d.Call}) || !emit(d) {
					_ = s.cancelPending()
					return
				}
			}
		}
	}
}
