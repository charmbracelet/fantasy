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

// Step makes one model call for s, forwarding deltas to yield (which may
// be nil). It commits only when the stream finishes: then it appends the
// assistant message, answers the calls it will not run (Rejected), and
// leaves the rest in s.Pending for RunTools. On a stream error, or when
// yield returns false (ErrStopped), only s.Usage changes. Step fails with
// ErrPending, changing nothing, while earlier calls are unanswered.
func (a *Agent) Step(ctx context.Context, s *State, yield func(Event) bool) (ResponseDone, error) {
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
		invalid []rawInput
	)
	for ev, err := range a.Model.Stream(ctx, a.request(s.Messages)) {
		if err != nil {
			return ResponseDone{Response: s.addUsage(&acc)}, err
		}
		ok := true
		switch ev.Kind {
		case fantasy.EventPartStart:
			if ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall && ev.Part.ToolCall != nil {
				tc := ev.Part.ToolCall
				open = append(open, openCall{index: ev.Index, id: ids.assign(s.Messages, tc.ID), name: tc.Name})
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
			ok = yield(ToolInputDelta{Index: ev.Index, CallID: o.id, Name: o.name, Delta: ev.Delta})
		case fantasy.EventPartEnd:
			if ev.Part == nil {
				break
			}
			p := *ev.Part
			switch {
			case p.Kind == fantasy.PartToolCall && p.ToolCall != nil:
				tc := *p.ToolCall
				if i := slices.IndexFunc(open, func(o openCall) bool { return o.index == ev.Index }); i >= 0 {
					ids.rename[tc.ID] = open[i].id
					tc.ID = open[i].id
					open = slices.Delete(open, i, i+1)
				} else {
					tc.ID = ids.assign(s.Messages, tc.ID)
				}
				// Persist only valid JSON; remember what was malformed so it
				// is never run with the placeholder.
				if len(tc.Input) == 0 {
					tc.Input = jsontext.Value("{}")
				} else if !tc.Input.IsValid() {
					invalid = append(invalid, rawInput{id: tc.ID, input: tc.Input})
					tc.Input = jsontext.Value("{}")
				}
				p.ToolCall = &tc
			case p.Kind == fantasy.PartToolResult && p.ToolResult != nil:
				if id, ok := ids.rename[p.ToolResult.CallID]; ok {
					tr := *p.ToolResult
					tr.CallID = id
					p.ToolResult = &tr
				}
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
	return s.commit(resp, len(open) == 0, invalid), nil
}

// commit records a finished response and decides which calls run. This is
// #360's truncation guard: run on a tool-calls finish, or on stop when
// every call is complete; anything else may be cut off.
func (s *State) commit(resp *fantasy.Response, closed bool, invalid []rawInput) ResponseDone {
	s.Messages = append(s.Messages, resp.Message)
	rd := ResponseDone{Response: resp}
	var calls []fantasy.ToolCall
	for _, p := range resp.Message.Parts {
		if p.Kind == fantasy.PartToolCall && !p.ToolCall.Provider {
			calls = append(calls, *p.ToolCall)
		}
	}
	if len(calls) == 0 {
		return rd
	}
	run := closed && (resp.Finish == fantasy.FinishToolCalls || resp.Finish == fantasy.FinishStop && len(invalid) == 0)
	var rejected []fantasy.ToolResult
	for _, c := range calls {
		var err error
		i := slices.IndexFunc(invalid, func(r rawInput) bool { return r.id == c.ID })
		switch {
		case !run:
			err = fmt.Errorf("%w (finish reason %s)", ErrTruncated, resp.Finish)
		case i >= 0:
			err = errInvalidInput
		default:
			continue
		}
		if i >= 0 {
			c.Input = invalid[i].input // events show what the model sent
		}
		r := toolResult(c, Result{}, err)
		rejected = append(rejected, r)
		rd.Rejected = append(rd.Rejected, ToolDone{Call: c, Result: r, Err: err})
	}
	s.Pending = calls
	_ = s.answer(rejected) // every rejected call is in Pending
	rd.Calls = slices.Clone(s.Pending)
	return rd
}

func (s *State) addUsage(acc *fantasy.Accumulator) *fantasy.Response {
	resp := acc.Response()
	s.Usage = s.Usage.Add(resp.Usage)
	return resp
}

func (a *Agent) request(msgs []fantasy.Message) *fantasy.Request {
	req := a.Request
	req.Messages = slices.Clip(msgs)
	if len(a.Tools) > 0 {
		tools := make([]fantasy.ToolSpec, 0, len(req.Tools)+len(a.Tools))
		tools = append(tools, req.Tools...)
		for _, t := range a.Tools {
			tools = append(tools, t.Spec())
		}
		req.Tools = tools
	}
	return &req
}

type openCall struct {
	index    int
	id, name string
}

type rawInput struct {
	id    string
	input jsontext.Value
}

// callIDs keeps tool call IDs unique across the whole transcript,
// deterministically: an empty ID becomes call_<n>, a repeat <id>_<n>,
// with the smallest unused n.
type callIDs struct {
	used   map[string]struct{}
	rename map[string]string // model's ID → assigned ID, for provider results
}

func (c *callIDs) assign(history []fantasy.Message, id string) string {
	if c.used == nil {
		c.used = make(map[string]struct{})
		c.rename = make(map[string]string)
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
		for n := 1; ; n++ {
			got = base + "_" + strconv.Itoa(n)
			if _, taken := c.used[got]; !taken {
				break
			}
		}
	}
	c.used[got] = struct{}{}
	c.rename[id] = got
	return got
}
