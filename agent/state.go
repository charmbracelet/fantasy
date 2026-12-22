package agent

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"charm.land/fantasy/v2"
)

// State is a conversation in progress. It is plain data: persist it as
// JSON, edit it at step boundaries, and resume it with another Run.
// State is used by one Run at a time; a concurrent Run or Step returns
// ErrBusy. Copies of a State share its busy guard: copying at StepDone is
// safe, and after the original Run ends the copy can Run on its own (a
// copy taken between runs is free at once).
//
// While calls are outstanding (Pending is not empty) the app may append
// messages, assistant ones included, but must not edit or remove the
// assistant message that made the calls: when the last call is answered,
// the tool message is inserted right after it.
type State struct {
	Messages []fantasy.Message `json:"messages"`
	// Pending holds the last assistant message's calls that still need an
	// answer, in call order.
	Pending []fantasy.ToolCall `json:"pending,omitzero"`
	// Resolved holds answers to that message's other calls until the tool
	// message is written.
	Resolved map[string]fantasy.ToolResult `json:"resolved,omitzero"`
	// Approved holds the IDs of pending calls the app said yes to (see
	// Approve): the next Run runs them without asking Policy again. An ID
	// leaves it when its call is answered.
	Approved []string `json:"approved,omitempty"`
	// Usage sums every model call, including failed and canceled ones.
	Usage fantasy.Usage `json:"usage,omitzero"`

	// encode lets Step's requests reuse the encoding of the history the
	// previous step sent (see fantasy.EncodeCache). It is not persisted;
	// copies of a State share it, which is safe, merely slower.
	encode *fantasy.EncodeCache
	// encodeAPI is the wire API encode was made for.
	encodeAPI string
	// running guards against two Runs or Steps on one State at once. It is
	// a pointer, allocated on first use, so copies of a State share it:
	// a copy taken during a Run is busy until the original ends (then
	// free), and a copy taken between runs is free. It is not persisted.
	running *atomic.Uint32
}

// stateRunningMu protects the lazy allocation of State.running so two
// concurrent first Runs on one fresh State share the same guard.
var stateRunningMu sync.Mutex

// acquire marks s busy for one Run or Step and returns the guard it took,
// which the holder clears when done; nil means another already holds it.
// The holder keeps the guard because the app may replace *s meanwhile.
func (s *State) acquire() *atomic.Uint32 {
	stateRunningMu.Lock()
	if s.running == nil {
		s.running = new(atomic.Uint32)
	}
	r := s.running
	stateRunningMu.Unlock()
	if !r.CompareAndSwap(0, 1) {
		return nil
	}
	return r
}

// encodeCache returns s's encode cache, made anew when the app switched to
// a model of another API, or nil when m's encoder cannot use one.
func (s *State) encodeCache(m fantasy.Model) *fantasy.EncodeCache {
	if api := fantasy.Describe(m).API; s.encode == nil || s.encodeAPI != api {
		s.encode, s.encodeAPI = fantasy.NewEncodeCache(m), api
	}
	return s.encode
}

// Resolve answers a pending call with a tool's output, as if the agent had
// run it. Answering the last one writes the tool message.
func (s *State) Resolve(id string, r Result, err error) error {
	i := slices.IndexFunc(s.Pending, func(c fantasy.ToolCall) bool { return c.ID == id })
	if i < 0 {
		return fmt.Errorf("agent: no pending tool call %q", id)
	}
	return s.answer([]fantasy.ToolResult{toolResult(s.Pending[i], r, contextError(context.Background(), err))})
}

// Approve lets a pending call run: the next Run (or RunTools given
// s.Approved) runs its tool without asking Policy again, as it stands in
// s.Pending. The approval is saved with s, so it can come from another
// process, long after Policy deferred the call. It answers Policy only: a
// tool that calls Confirm still asks, and a tool without a Run still waits
// for Resolve.
func (s *State) Approve(callID string) error {
	if !slices.ContainsFunc(s.Pending, func(c fantasy.ToolCall) bool { return c.ID == callID }) {
		return fmt.Errorf("agent: no pending tool call %q", callID)
	}
	if !slices.Contains(s.Approved, callID) {
		// Copies of State share Approved; never append to its array.
		s.Approved = append(slices.Clip(s.Approved), callID)
	}
	return nil
}

// Deny answers a pending call with an error result telling the model
// reason, or "permission denied" when that is empty: what a Policy that
// denied the call would have done.
func (s *State) Deny(callID, reason string) error {
	return s.Resolve(callID, Result{}, deny(Denied(reason)))
}

// Apply records a RunTools batch run over all of s.Pending (as Run does):
// its results answer their calls, and its Pending becomes s.Pending,
// carrying any input Policy rewrote, and repaired calls replace theirs in
// the assistant message. Answering the last call writes the tool message.
// The batch must answer or defer each of s.Pending exactly once. One that
// leaves a call out, as the empty one RunTools returns with an error does,
// or names one twice is refused and s is unchanged.
func (s *State) Apply(b Batch) error {
	if err := s.checkPending(b.Results, b.Pending); err != nil {
		return err
	}
	if err := s.checkBatch(b); err != nil {
		return err
	}
	if err := s.recordCalls(b.Repaired, "repaired"); err != nil {
		return err
	}
	if err := s.recordCalls(b.rewritten, "rewritten"); err != nil {
		return err
	}
	// A repaired call is not the one that was approved.
	s.keepApproved(func(id string) bool {
		return !slices.ContainsFunc(b.Repaired, func(c fantasy.ToolCall) bool { return c.ID == id })
	})
	return s.settle(b.Results, slices.Clone(b.Pending))
}

// checkBatch checks that b holds each pending call once, counting by ID.
func (s *State) checkBatch(b Batch) error {
	left := make(map[string]int, len(s.Pending))
	for _, c := range s.Pending {
		left[c.ID]++
	}
	for _, r := range b.Results {
		left[r.CallID]--
	}
	for _, c := range b.Pending {
		left[c.ID]--
	}
	for _, c := range s.Pending {
		switch n := left[c.ID]; {
		case n > 0:
			return fmt.Errorf("agent: the batch leaves out pending tool call %q", c.ID)
		case n < 0:
			return fmt.Errorf("agent: the batch has tool call %q more than once", c.ID)
		}
	}
	return nil
}

// cancelPending answers every outstanding call as canceled.
func (s *State) cancelPending() error {
	results := make([]fantasy.ToolResult, len(s.Pending))
	for i, c := range s.Pending {
		results[i] = toolResult(c, Result{}, contextError(context.Background(), context.Canceled))
	}
	return s.answer(results)
}

// answer answers some pending calls; the rest stay pending.
func (s *State) answer(results []fantasy.ToolResult) error {
	if err := s.checkPending(results, nil); err != nil {
		return err
	}
	remaining := slices.DeleteFunc(slices.Clone(s.Pending), func(c fantasy.ToolCall) bool {
		return slices.ContainsFunc(results, func(r fantasy.ToolResult) bool { return r.CallID == c.ID })
	})
	return s.settle(results, remaining)
}

func (s *State) checkPending(results []fantasy.ToolResult, pending []fantasy.ToolCall) error {
	isPending := func(id string) bool {
		return slices.ContainsFunc(s.Pending, func(c fantasy.ToolCall) bool { return c.ID == id })
	}
	for _, r := range results {
		if !isPending(r.CallID) {
			return fmt.Errorf("agent: no pending tool call %q", r.CallID)
		}
	}
	for _, c := range pending {
		if !isPending(c.ID) {
			return fmt.Errorf("agent: no pending tool call %q", c.ID)
		}
	}
	return nil
}

// settle stores results, makes remaining the pending set, and writes the
// tool message once nothing is pending. It stores deep copies so the
// caller and its events own separate data from State.
func (s *State) settle(results []fantasy.ToolResult, remaining []fantasy.ToolCall) error {
	results = cloneToolResults(results)
	remaining = cloneToolCalls(remaining)
	s.keepApproved(func(id string) bool {
		return slices.ContainsFunc(remaining, func(c fantasy.ToolCall) bool { return c.ID == id })
	})
	switch {
	case len(remaining) == 0 && len(s.Resolved) == 0 &&
		slices.EqualFunc(results, s.Pending, func(r fantasy.ToolResult, c fantasy.ToolCall) bool { return r.CallID == c.ID }):
		// Fast path: one batch answered every call, in order.
		s.Pending = nil
		if len(results) == 0 {
			return nil
		}
		return s.insertToolMessage(results)
	case len(results) > 0:
		if s.Resolved == nil {
			s.Resolved = make(map[string]fantasy.ToolResult, len(results))
		} else {
			// Copies of State share Resolved; write to our own map.
			s.Resolved = maps.Clone(s.Resolved)
		}
		for _, r := range results {
			s.Resolved[r.CallID] = r
		}
	}
	s.Pending = remaining
	if len(s.Pending) > 0 || len(s.Resolved) == 0 {
		return nil
	}
	return s.flush()
}

// keepApproved drops the approvals keep refuses, leaving copies of s alone.
func (s *State) keepApproved(keep func(id string) bool) {
	var kept []string
	for _, id := range s.Approved {
		if keep(id) {
			kept = append(kept, id)
		}
	}
	s.Approved = kept
}

// flush writes the tool message from Resolved, in call order.
func (s *State) flush() error {
	ai := s.caller(func(id string) bool { _, ok := s.Resolved[id]; return ok })
	if ai < 0 {
		return fmt.Errorf("agent: tool results but no assistant message")
	}
	results := make([]fantasy.ToolResult, 0, len(s.Resolved))
	for _, p := range s.Messages[ai].Parts {
		if p.Kind != fantasy.PartToolCall || p.ToolCall == nil {
			continue
		}
		r, ok := s.Resolved[p.ToolCall.ID]
		if !ok {
			return fmt.Errorf("agent: tool call %q has no result", p.ToolCall.ID)
		}
		results = append(results, r)
	}
	s.Resolved = nil
	return s.insertToolMessage(results)
}

func (s *State) insertToolMessage(results []fantasy.ToolResult) error {
	ai := s.caller(func(id string) bool { return id == results[0].CallID })
	if ai < 0 {
		return fmt.Errorf("agent: tool results but no assistant message")
	}
	parts := make([]fantasy.Part, len(results))
	for i := range results {
		parts[i] = fantasy.Part{Kind: fantasy.PartToolResult, ToolResult: &results[i]}
	}
	s.Messages = slices.Insert(slices.Clip(s.Messages), ai+1, fantasy.Message{Role: fantasy.RoleTool, Parts: parts})
	return nil
}

// caller returns the index of the last assistant message holding a tool
// call whose ID has accepts, or -1. That is not always the last assistant
// message: the app may append others while calls are pending.
func (s *State) caller(has func(id string) bool) int {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Role != fantasy.RoleAssistant {
			continue
		}
		for _, p := range s.Messages[i].Parts {
			if p.Kind == fantasy.PartToolCall && p.ToolCall != nil && has(p.ToolCall.ID) {
				return i
			}
		}
	}
	return -1
}
