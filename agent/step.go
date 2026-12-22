package agent

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strconv"

	"charm.land/fantasy/v2"
)

// Step makes one model call for s, forwarding ResponseStart, the deltas
// and ToolInputStart to yield (which may be nil). It commits only when
// the stream finishes: then it appends the assistant message, answers the
// calls of a truncated response (Rejected), and leaves the rest in
// s.Pending for RunTools. Step fails with ErrPending, changing nothing,
// while earlier calls are unanswered.
//
// An error, even after output, discards the response: nothing is
// committed, and only s.Usage changes, counting the failed attempt. The
// same holds when yield returns false (ErrStopped). Retrying after output
// therefore happens above Step, by calling it again; a model that restarts
// its response itself (a second EventStart) makes Step start over too,
// with a new ResponseStart, keeping only the last attempt's output.
func (a *Agent) Step(ctx context.Context, s *State, yield func(Event) bool) (ResponseDone, error) {
	guard := s.acquire()
	if guard == nil {
		return ResponseDone{}, ErrBusy
	}
	defer guard.Store(0)
	if err := a.validateTools(); err != nil {
		return ResponseDone{}, err
	}
	return a.step(ctx, s, yield)
}

// step is Step without the busy guard or tool validation, for Run, which
// holds the guard for the whole run and validated the tools at its start.
func (a *Agent) step(ctx context.Context, s *State, yield func(Event) bool) (ResponseDone, error) {
	if yield == nil {
		yield = func(Event) bool { return true }
	}
	if len(s.Pending) > 0 {
		return ResponseDone{}, ErrPending
	}
	if len(s.Resolved) > 0 {
		return ResponseDone{}, fmt.Errorf("agent: State.Resolved is set but nothing is pending")
	}
	var (
		acc     fantasy.Accumulator
		ids     callIDs
		open    []openCall
		started bool
	)
	req := a.request(s.Messages)
	if req.EncodeCache == nil {
		req.EncodeCache = s.encodeCache(a.Model)
	}
	for ev, err := range a.Model.Stream(ctx, req) {
		if err != nil {
			// With ctx live, a timeout is the model's failure, not a cancel.
			if ctx.Err() != nil {
				err = contextError(ctx, err)
			}
			return ResponseDone{Response: s.addUsage(&acc)}, err
		}
		ok := true
		switch ev.Kind {
		case fantasy.EventStart:
			if started {
				// The model restarted its response; the Accumulator drops
				// the old one, so bank its usage and forget its calls.
				s.addUsage(&acc)
				ids, open = callIDs{}, open[:0]
			}
			started = true
			ok = yield(ResponseStart{Info: ev.Info})
		case fantasy.EventPartStart:
			if ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall && ev.Part.ToolCall != nil {
				tc := ev.Part.ToolCall
				o := openCall{index: ev.Index, id: ids.assign(s.Messages, tc.ID), name: tc.Name, itemID: tc.ItemID}
				open = append(open, o)
				ok = yield(ToolInputStart{Index: o.index, CallID: o.id, Name: o.name, ItemID: o.itemID})
			}
		case fantasy.EventTextDelta:
			ok = yield(TextDelta{Index: ev.Index, Text: ev.Delta})
		case fantasy.EventReasoningDelta:
			ok = yield(ReasoningDelta{Index: ev.Index, Text: ev.Delta})
		case fantasy.EventToolInputDelta:
			var o openCall
			if i := slices.IndexFunc(open, func(o openCall) bool { return o.index == ev.Index }); i >= 0 {
				o = open[i]
			}
			ok = yield(ToolInputDelta{Index: ev.Index, CallID: o.id, Name: o.name, ItemID: o.itemID, Delta: ev.Delta})
		case fantasy.EventPartEnd:
			if ev.Part == nil {
				break
			}
			p := *ev.Part
			switch {
			case p.Kind == fantasy.PartToolCall && p.ToolCall != nil:
				tc := *p.ToolCall
				if i := slices.IndexFunc(open, func(o openCall) bool { return o.index == ev.Index }); i >= 0 {
					tc.ID = open[i].id
					open = slices.Delete(open, i, i+1)
				} else {
					tc.ID = ids.assign(s.Messages, tc.ID)
				}
				normalizeInput(&tc)
				p.ToolCall = &tc
			}
			ev.Part = &p
		}
		acc.Add(ev)
		if !ok {
			return ResponseDone{Response: s.addUsage(&acc)}, ErrStopped
		}
	}
	resp := s.addUsage(&acc)
	if !acc.Finished() {
		return ResponseDone{Response: resp}, fantasy.ErrNoFinish
	}
	return s.commit(resp, len(open) == 0), nil
}

// commit records a finished response and decides whether its calls run.
// Calls run only when the response cannot have been cut off in the middle
// of a call: every tool call part was closed, and the model either stopped
// to call tools (FinishToolCalls, whose calls may be Invalid and go to
// RunTools to be repaired or answered) or stopped normally (FinishStop)
// with no Invalid call. A stop with an Invalid call, or any other finish
// (length, content filter, unknown), may be truncated, so its calls are
// answered with ErrTruncated and never run.
func (s *State) commit(resp *fantasy.Response, closed bool) ResponseDone {
	// State owns a deep copy of the assistant message; resp and the events
	// built from it own another, so editing an event never edits history.
	s.Messages = append(slices.Clip(s.Messages), cloneMessage(resp.Message))
	rd := ResponseDone{Response: resp}
	var calls []fantasy.ToolCall
	for _, p := range resp.Message.Parts {
		if p.Kind == fantasy.PartToolCall && p.ToolCall != nil {
			calls = append(calls, cloneToolCall(*p.ToolCall))
		}
	}
	if len(calls) == 0 {
		return rd
	}
	s.Pending = cloneToolCalls(calls)
	s.Approved = nil // nothing was pending, so nothing of these is approved
	invalid := slices.ContainsFunc(calls, func(c fantasy.ToolCall) bool { return c.Invalid })
	if closed && (resp.Finish == fantasy.FinishToolCalls || resp.Finish == fantasy.FinishStop && !invalid) {
		rd.Calls = calls
		return rd
	}
	err := fmt.Errorf("%w (finish reason %s)", ErrTruncated, resp.Finish)
	results := make([]fantasy.ToolResult, len(calls))
	for i, c := range calls {
		results[i] = toolResult(c, Result{}, err)
		rd.Rejected = append(rd.Rejected, ToolDone{Call: cloneToolCall(c), Result: cloneToolResult(results[i]), Err: err})
	}
	_ = s.answer(results) // every call is pending
	return rd
}

// normalizeInput makes Input valid JSON, as adapters already do: empty
// means {}, and unparseable text is kept as a JSON string marked Invalid,
// so it persists and is never run as an object.
func normalizeInput(tc *fantasy.ToolCall) {
	switch {
	case len(tc.Input) == 0:
		tc.Input = jsontext.Value("{}")
	case !tc.Input.IsValid():
		tc.Input, _ = jsontext.AppendQuote(nil, tc.Input)
		tc.Invalid = true
	}
}

func (s *State) addUsage(acc *fantasy.Accumulator) *fantasy.Response {
	resp := acc.Response()
	s.Usage = s.Usage.Add(resp.Usage)
	return resp
}

// NextRequest returns the request the next Step on s would send: the
// Request template deep-copied with Request.Clone, s's messages set, the
// tools' specs appended and the ToolChoice rule applied. Cache warmers and
// token counters use it to send exactly the prefix the agent will.
// Editing everything except Messages and Option values leaves the template
// and s alone: Messages shares s's history (treat it as read-only), and
// Option values are shared by design (replace or treat as read-only; see
// Request.Clone). Only Step's own request carries s's EncodeCache, so
// NextRequest leaves s untouched.
func (a *Agent) NextRequest(s *State) *fantasy.Request { return a.request(s.Messages) }

func (a *Agent) request(msgs []fantasy.Message) *fantasy.Request {
	req := a.Request
	if len(a.Tools) > 0 {
		tools := make([]fantasy.ToolSpec, 0, len(req.Tools)+len(a.Tools))
		tools = append(tools, req.Tools...)
		for _, t := range a.Tools {
			tools = append(tools, t.Spec())
		}
		req.Tools = tools
	}
	out := req.Clone()
	// Messages points at State's history rather than a deep copy; Step and
	// middleware treat it as read-only.
	out.Messages = slices.Clip(msgs)
	if m := out.ToolChoice.Mode; (m == fantasy.ToolRequired || m == fantasy.ToolNamed) && !a.KeepToolChoice && calledThisTurn(msgs) {
		out.ToolChoice = fantasy.ToolChoice{}
	}
	return out
}

// calledThisTurn reports whether the model already emitted a tool call
// (even one that failed or was denied) since the last user message. A
// forced tool choice is honored once per turn: forcing it on every step
// loops forever unless a tool halts the run.
func calledThisTurn(msgs []fantasy.Message) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		switch msgs[i].Role {
		case fantasy.RoleUser:
			return false
		case fantasy.RoleAssistant:
			for _, p := range msgs[i].Parts {
				if p.Kind == fantasy.PartToolCall {
					return true
				}
			}
		}
	}
	return false
}

type openCall struct {
	index    int
	id, name string
	itemID   string
}

// callIDs keeps tool call IDs unique across the whole transcript,
// deterministically: an empty ID becomes call_<n>, a repeat <id>_<n>,
// with the smallest unused n.
type callIDs struct {
	used map[string]struct{}
	next map[string]int // next suffix to try per base ID
}

func (c *callIDs) assign(history []fantasy.Message, id string) string {
	if c.used == nil {
		c.used = make(map[string]struct{})
		c.next = make(map[string]int)
		for _, m := range history {
			for _, p := range m.Parts {
				switch {
				case p.ToolCall != nil:
					c.used[p.ToolCall.ID] = struct{}{}
				case p.ToolResult != nil:
					c.used[p.ToolResult.CallID] = struct{}{}
				}
			}
		}
	}
	got := id
	if _, taken := c.used[got]; taken || got == "" {
		base := cmp.Or(id, "call")
		n := max(c.next[base], 1)
		for {
			got = base + "_" + strconv.Itoa(n)
			n++
			if _, taken := c.used[got]; !taken {
				break
			}
		}
		c.next[base] = n
	}
	c.used[got] = struct{}{}
	return got
}
