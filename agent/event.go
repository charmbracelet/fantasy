package agent

import "charm.land/fantasy/v2"

// Event is one item of a run. Switch on its concrete type. Events are
// delivered on the caller's goroutine, one at a time.
type Event interface{ agentEvent() }

// ResponseStart opens a model response; Info is the model's (it may be
// nil). A model that restarts its response below Step (retrying after
// output) sends another ResponseStart: discard what the deltas since the
// last one built, as Step does. The deltas after the last ResponseStart
// are exactly what ResponseDone commits.
type ResponseStart struct {
	Info *fantasy.ResponseInfo
}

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

// ToolInputStart opens tool call part Index while the model streams its
// input; CallID is the ID the call will carry in history. ToolInputDelta
// events for it follow. ItemID is the provider's output-item id for the
// call (fantasy.ToolCall.ItemID), empty when the API reports none.
type ToolInputStart struct {
	Index  int
	CallID string
	Name   string
	ItemID string
}

// ToolInputDelta appends Delta to the input of tool call CallID while the
// model streams it. The input is not complete until ToolStart. ItemID is
// the provider's output-item id for the call, empty when the API reports
// none.
type ToolInputDelta struct {
	Index  int
	CallID string
	Name   string
	ItemID string
	Delta  string
}

// ResponseDone carries a snapshot of a finished model response, after it
// is recorded in State and before any Policy or tool runs: the point to
// persist it or inspect the whole batch. Editing it does not edit State or
// the next request. Calls will be dispatched; Rejected were
// answered without running because the response was truncated. Breaking
// out of Run here answers Calls as canceled; nothing runs.
type ResponseDone struct {
	Response *fantasy.Response
	Calls    []fantasy.ToolCall
	Rejected []ToolDone
}

// ToolStart carries a complete call, sent before it is dispatched: the
// call as the model sent it, or as Repair fixed it. A Policy Decision.Input
// rewrite applies after ToolStart is yielded, so ToolStart.Call.Input stays
// the original while the tool, ToolDone.Call.Input and history see the
// rewritten input. Every ToolStart is followed by exactly one ToolDone,
// unless the call ends up in StepDone.Pending. Tools the API ran itself
// arrive as provider parts in the response, not as ToolStart events.
type ToolStart struct {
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

// ToolDone carries a snapshot of a call's result. Call holds the input
// the tool ran with. Err is the error behind an error result (ErrDenied,
// ErrHalt, ErrPanic, a context error, the tool's own); Meta is the tool's
// Result.Meta. Editing Result or Call does not edit State or the next
// request.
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
// Halt reports whether a tool or Policy halted the run.
type StepDone struct {
	Response *fantasy.Response
	Pending  []fantasy.ToolCall
	Halt     bool
}

func (ResponseStart) agentEvent()  {}
func (TextDelta) agentEvent()      {}
func (ResponseDone) agentEvent()   {}
func (ReasoningDelta) agentEvent() {}
func (ToolInputStart) agentEvent() {}
func (ToolInputDelta) agentEvent() {}
func (ToolStart) agentEvent()      {}
func (ToolRepaired) agentEvent()   {}
func (ToolWaiting) agentEvent()    {}
func (ToolRunning) agentEvent()    {}
func (ToolDone) agentEvent()       {}
func (StepDone) agentEvent()       {}
