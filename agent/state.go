package agent

import (
	"context"
	"fmt"
	"slices"

	"charm.land/fantasy/v2"
)

// State is a conversation in progress. It is plain data: persist it as
// JSON, edit it at step boundaries, and resume it with another Run.
//
// While calls are outstanding (Pending is not empty) the app may append
// messages, but must not edit or remove the assistant message that made
// the calls: when the last call is answered, the tool message is inserted
// right after it.
type State struct {
	Messages []fantasy.Message `json:"messages"`
	// Pending holds the last assistant message's calls that still need an
	// answer, in call order.
	Pending []fantasy.ToolCall `json:"pending,omitzero"`
	// Resolved holds answers to that message's other calls until the tool
	// message is written.
	Resolved map[string]fantasy.ToolResult `json:"resolved,omitzero"`
	// Usage sums every model call, including failed and canceled ones.
	Usage fantasy.Usage `json:"usage,omitzero"`
}

// Resolve answers a pending call with a tool's output, as if the agent had
// run it. Answering the last one writes the tool message.
func (s *State) Resolve(id string, r Result, err error) error {
	i := slices.IndexFunc(s.Pending, func(c fantasy.ToolCall) bool { return c.ID == id })
	if i < 0 {
		return fmt.Errorf("agent: no pending tool call %q", id)
	}
	return s.answer([]fantasy.ToolResult{toolResult(s.Pending[i], r, err)})
}

// Apply records a RunTools batch over s.Pending: its results answer their
// calls, and its pending calls stay pending. Answering the last call
// writes the tool message.
func (s *State) Apply(b Batch) error {
	return s.answer(b.Results)
}

// cancelPending answers every outstanding call as canceled.
func (s *State) cancelPending() error {
	results := make([]fantasy.ToolResult, len(s.Pending))
	for i, c := range s.Pending {
		results[i] = toolResult(c, Result{}, context.Canceled)
	}
	return s.answer(results)
}

func (s *State) answer(results []fantasy.ToolResult) error {
	if len(results) == 0 {
		return nil
	}
	for _, r := range results {
		if !slices.ContainsFunc(s.Pending, func(c fantasy.ToolCall) bool { return c.ID == r.CallID }) {
			return fmt.Errorf("agent: no pending tool call %q", r.CallID)
		}
	}
	// Fast path: one batch answered every call, in order.
	if len(s.Resolved) == 0 && len(results) == len(s.Pending) &&
		slices.EqualFunc(results, s.Pending, func(r fantasy.ToolResult, c fantasy.ToolCall) bool { return r.CallID == c.ID }) {
		s.Pending = nil
		return s.insertToolMessage(results)
	}
	if s.Resolved == nil {
		s.Resolved = make(map[string]fantasy.ToolResult, len(results))
	}
	for _, r := range results {
		s.Resolved[r.CallID] = r
	}
	s.Pending = slices.DeleteFunc(s.Pending, func(c fantasy.ToolCall) bool {
		_, ok := s.Resolved[c.ID]
		return ok
	})
	if len(s.Pending) > 0 {
		return nil
	}
	return s.flush()
}

// flush writes the tool message from Resolved, in call order.
func (s *State) flush() error {
	ai := s.lastAssistant()
	if ai < 0 {
		return fmt.Errorf("agent: tool results but no assistant message")
	}
	results := make([]fantasy.ToolResult, 0, len(s.Resolved))
	for _, p := range s.Messages[ai].Parts {
		if p.Kind != fantasy.PartToolCall || p.ToolCall.Provider {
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
	ai := s.lastAssistant()
	if ai < 0 {
		return fmt.Errorf("agent: tool results but no assistant message")
	}
	parts := make([]fantasy.Part, len(results))
	for i := range results {
		parts[i] = fantasy.Part{Kind: fantasy.PartToolResult, ToolResult: &results[i]}
	}
	s.Messages = slices.Insert(s.Messages, ai+1, fantasy.Message{Role: fantasy.RoleTool, Parts: parts})
	return nil
}

func (s *State) lastAssistant() int {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Role == fantasy.RoleAssistant {
			return i
		}
	}
	return -1
}
