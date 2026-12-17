package agent

import "charm.land/fantasy/v2"

// Event is one item of a run. Switch on its concrete type. Events are
// delivered on the caller's goroutine, one at a time.
type Event interface{ agentEvent() }

// TextDelta appends Text to text part Index of the response.
type TextDelta struct {
	Index int
	Text  string
}

// ReasoningDelta appends Text to reasoning part Index of the response.
type ReasoningDelta struct {
	Index int
	Text  string
}

// ToolInputDelta appends Delta to the input of tool call CallID while the
// model streams it. The input is not complete until ToolCall.
type ToolInputDelta struct {
	Index  int
	CallID string
	Name   string
	Delta  string
}

// ResponseDone carries a finished model response, after it is recorded in
// State and before any Policy or tool runs: the point to persist it or
// inspect the whole batch. Calls will be dispatched; Rejected were
// answered without running because the response was truncated. Breaking
// out of Run here answers Calls as canceled; nothing runs.
type ResponseDone struct {
	Response *fantasy.Response
	Calls    []fantasy.ToolCall
	Rejected []ToolDone
}

// ToolCall is a complete call, sent before it is dispatched. Every
// ToolCall is followed by exactly one ToolDone, unless the call ends up in
// StepDone.Pending. Calls the API ran itself (Call.Provider) get neither;
// their result is part of the response.
type ToolCall struct {
	Call fantasy.ToolCall
}

// ToolRepaired means Agent.Repair fixed an invalid call before Policy saw
// it. Repaired, with the same ID, is what runs and what history records.
type ToolRepaired struct {
	Original fantasy.ToolCall
	Repaired fantasy.ToolCall
}

// ToolWaiting means the tool is inside Confirm, waiting on the app.
type ToolWaiting struct {
	CallID  string
	Request any
}

// ToolRunning means the tool started, or Confirm said yes. Measure
// durations from the last ToolRunning.
type ToolRunning struct {
	CallID string
}

// ToolDone carries a call's result. Call holds the input the tool ran
// with. Err is the error behind an error result (ErrDenied, ErrHalt, a
// context error, the tool's own); Meta is the tool's Result.Meta.
type ToolDone struct {
	Call   fantasy.ToolCall
	Result fantasy.ToolResult
	Meta   any
	Err    error
}

// StepDone ends a step: one model call and its tool batch. It is the safe
// point to edit State, swap the model or tools, or stop. Response carries
// the message, finish reason and the step's usage, even when its tools
// were canceled; it is nil when the step only finished calls left pending
// by an earlier run. Pending lists the calls still awaiting an answer.
type StepDone struct {
	Response *fantasy.Response
	Pending  []fantasy.ToolCall
}

func (TextDelta) agentEvent()      {}
func (ResponseDone) agentEvent()   {}
func (ReasoningDelta) agentEvent() {}
func (ToolInputDelta) agentEvent() {}
func (ToolCall) agentEvent()       {}
func (ToolRepaired) agentEvent()   {}
func (ToolWaiting) agentEvent()    {}
func (ToolRunning) agentEvent()    {}
func (ToolDone) agentEvent()       {}
func (StepDone) agentEvent()       {}
