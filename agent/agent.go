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
	"fmt"
	"iter"

	"charm.land/fantasy/v2"
)

// Agent holds what stays fixed across steps. Change any field between
// steps (at StepDone), never during one.
type Agent struct {
	Model fantasy.Model
	// Request is a read-only template for every model call; do not edit it
	// during runs. Messages come from State; the specs of Tools are
	// appended to Request.Tools. Each request (Step's and NextRequest's) is
	// a deep copy made with Request.Clone, so editing its Header,
	// Stop, Options slice, Temperature/TopP/TopK, Reasoning, Output, System,
	// ToolChoice or ToolSpecs (Schema, Extra, Cache) leaves the template
	// and other runs alone. Messages in the copy points at State's history
	// and must be treated as read-only: editing it edits State. Option
	// VALUES in Options are shared by design, even pointers: treat them as
	// read-only, or replace them through SetOption. A required or named ToolChoice
	// applies until the model emits a tool call in the current turn (since
	// the last user message); later steps use auto, unless KeepToolChoice
	// is set. NextRequest returns the request a step sends. Unless
	// Request.EncodeCache is set, each State keeps its own, so a step
	// encodes only the history the last step did not send.
	Request fantasy.Request
	Tools   []Tool
	// Repair, when set, may fix a call with Invalid input or an unknown
	// tool name, once, before Policy and in the call's goroutine. The fix
	// keeps the call's ID, must name a tool and carry a JSON object, and
	// replaces the call in history; otherwise the original error stands.
	// Calls from a truncated response are never repaired. A panic in Repair
	// is recovered into an error result wrapping ErrPanic.
	Repair func(ctx context.Context, call fantasy.ToolCall, err error) (fantasy.ToolCall, bool)
	// Policy decides each call before it runs, in the call's goroutine. A
	// panic in Policy is recovered into an error result wrapping ErrPanic.
	// A Decision.Input rewrite replaces the call input and is recorded in
	// history when the batch is applied to State.
	Policy func(ctx context.Context, call fantasy.ToolCall) Decision
	// Confirm backs agent.Confirm inside tools, in the tool's goroutine.
	// When nil, a confirmer from the context (WithConfirmer, or an outer
	// agent running this one inside a tool) is used; with neither,
	// agent.Confirm denies.
	Confirm func(ctx context.Context, call fantasy.ToolCall, request any) error
	// MaxParallel caps concurrent parallel tool calls; zero or negative
	// means 5.
	MaxParallel int
	// MaxSteps, when positive, caps the model calls of one Run. A Run
	// whose model still wants to go on after that many yields ErrMaxSteps.
	MaxSteps int
	// KeepToolChoice forces a required or named ToolChoice on every step.
	// Pair it with a tool that halts (ErrHalt) or with MaxSteps, or Run
	// never ends.
	KeepToolChoice bool
}

// Run drives steps until the model stops calling tools, a call stays
// pending, a tool or Policy halts, ctx ends, or the caller breaks. Each
// step yields ResponseStart, ToolInputStart and the deltas, ResponseDone,
// the tool events, then StepDone. Breaking or canceling answers every
// outstanding call as canceled. Calls still pending when Run starts go
// through RunTools (and Policy) again first.
//
// A nil error with s.Pending non-empty means the run paused: a later Run
// re-runs Policy for those pending calls before they run or stay pending
// again, except those State.Approve approved, which run without asking.
// StepDone.Halt reports whether a tool or Policy halted the run.
// State is used by one Run at a time; a concurrent Run yields ErrBusy.
//
// A model error ends Run with nothing of that response committed (see
// Step); State.Usage still counts the attempt. Retrying is the caller's
// call: run again on the same State, or put fantasy.WithRetry on the
// Model, which retries only before output.
//
// ErrMaxSteps comes after the last step's StepDone, with its tool results
// committed: another Run on s continues where this one stopped, with
// MaxSteps steps of its own. A reply that calls no tools ends Run without
// the error, even at the cap, and finishing calls an earlier run left
// pending is not a step.
func (a *Agent) Run(ctx context.Context, s *State) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		guard := s.acquire()
		if guard == nil {
			yield(nil, ErrBusy)
			return
		}
		defer guard.Store(0)
		if err := a.validateTools(); err != nil {
			yield(nil, err)
			return
		}
		stopped := false
		emit := func(e Event) bool {
			if !stopped && !yield(e, nil) {
				stopped = true
			}
			return !stopped
		}
		var resp *fantasy.Response
		for steps := 0; ; steps++ {
			if len(s.Pending) > 0 {
				// RunTools would validate the tools again; Run did at its
				// start and the Agent does not change during a run.
				b := a.runToolsMany(ctx, s.Pending, s.Approved, emit)
				err := s.Apply(b)
				if stopped {
					return
				}
				if err != nil {
					yield(nil, err)
					return
				}
				if !yield(StepDone{Response: cloneResponse(resp), Pending: cloneToolCalls(s.Pending), Halt: b.Halt}, nil) {
					return
				}
				if err := ctx.Err(); err != nil {
					yield(nil, contextError(ctx, err))
					return
				}
				if b.Halt || len(s.Pending) > 0 {
					return
				}
			} else if resp != nil {
				yield(StepDone{Response: cloneResponse(resp)}, nil)
				return
			}
			if a.MaxSteps > 0 && steps >= a.MaxSteps {
				yield(nil, ErrMaxSteps)
				return
			}
			rd, err := a.step(ctx, s, emit)
			if stopped {
				return
			}
			if err != nil {
				yield(nil, err)
				return
			}
			resp = cloneResponse(rd.Response)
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

// validateTools rejects tools whose names would make dispatch ambiguous:
// an empty name, a duplicate within Tools or Request.Tools, or a name also
// in Request.Tools.
func (a *Agent) validateTools() error {
	inRequest := make(map[string]struct{}, len(a.Request.Tools))
	for i, t := range a.Request.Tools {
		if t.Name == "" {
			return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Message: fmt.Sprintf("Request.Tools %d has an empty name", i)}
		}
		if _, dup := inRequest[t.Name]; dup {
			return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Message: fmt.Sprintf("duplicate tool name %q in Request.Tools", t.Name)}
		}
		inRequest[t.Name] = struct{}{}
	}
	seen := make(map[string]struct{}, len(a.Tools))
	for i, t := range a.Tools {
		if t.Name == "" {
			return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Message: fmt.Sprintf("tool %d has an empty name", i)}
		}
		if _, dup := seen[t.Name]; dup {
			return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Message: fmt.Sprintf("duplicate tool name %q", t.Name)}
		}
		if _, shadow := inRequest[t.Name]; shadow {
			return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Message: fmt.Sprintf("tool name %q is also in Request.Tools", t.Name)}
		}
		seen[t.Name] = struct{}{}
	}
	return nil
}
