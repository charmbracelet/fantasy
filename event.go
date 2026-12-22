package fantasy

import (
	"encoding/json/jsontext"
	"net/http"
)

// EventKind says what an Event carries.
type EventKind uint8

// The kinds of event.
const (
	// EventStart opens the response; Info is set.
	EventStart EventKind = iota + 1
	// EventPartStart opens part Index; Part holds its kind, and for tool
	// calls the ID and Name.
	EventPartStart
	// EventTextDelta appends Delta to the text of part Index.
	EventTextDelta
	// EventReasoningDelta appends Delta to the reasoning of part Index.
	EventReasoningDelta
	// EventToolInputDelta appends Delta to the tool input of part Index.
	EventToolInputDelta
	// EventPartEnd closes part Index; Part is the complete part.
	EventPartEnd
	// EventUsage reports token counts; zero fields were not reported, so
	// combine events with Usage.Merge.
	EventUsage
	// EventFinish ends the response; Finish is set, and Info, when set,
	// carries FinishRaw and any trailers.
	EventFinish
	// EventKeepalive says the connection is alive though nothing was
	// produced (an SSE comment line, an Anthropic ping). It carries no
	// data and may come anywhere before the stream ends, even before
	// EventStart. Collect, Accumulator and agent ignore it; WithIdleTimeout
	// counts it as activity.
	EventKeepalive
)

var eventKindNames = [...]string{
	EventStart:          "start",
	EventPartStart:      "part_start",
	EventTextDelta:      "text_delta",
	EventReasoningDelta: "reasoning_delta",
	EventToolInputDelta: "tool_input_delta",
	EventPartEnd:        "part_end",
	EventUsage:          "usage",
	EventFinish:         "finish",
	EventKeepalive:      "keepalive",
}

func (k EventKind) String() string { return nameOf(eventKindNames[:], uint8(k), "EventKind") }

// Event is one item of a model stream. It is a plain struct so that
// streaming a delta does not allocate. It may gain fields, so comparing
// Events (or Usage) with == is not promised to keep compiling; switch on
// Kind instead.
type Event struct {
	Kind   EventKind
	Index  int
	Delta  string
	Part   *Part
	Usage  *Usage
	Finish FinishReason
	Info   *ResponseInfo
}

// FinishReason is why the model stopped. The zero FinishReason means unset:
// no EventFinish was seen, or it did not say.
type FinishReason uint8

// The finish reasons.
const (
	// FinishUnknown is a finish this package has no category for: a stop
	// reason it does not know, or one that reports a failure. Read
	// ResponseInfo.FinishRaw and FinishMessage: Gemini's
	// MALFORMED_FUNCTION_CALL and Converse's malformed_tool_use mean the
	// model failed to produce a valid tool call, and the caller should
	// retry or surface the message.
	FinishUnknown FinishReason = iota + 1
	FinishStop
	FinishLength
	FinishToolCalls
	FinishContentFilter
)

var finishNames = [...]string{
	FinishUnknown:       "unknown",
	FinishStop:          "stop",
	FinishLength:        "length",
	FinishToolCalls:     "tool_calls",
	FinishContentFilter: "content_filter",
}

func (f FinishReason) String() string { return nameOf(finishNames[:], uint8(f), "FinishReason") }

// MarshalText writes the reason's name. The zero FinishReason is written as
// ""; any other value without a name is an error.
func (f FinishReason) MarshalText() ([]byte, error) {
	return marshalName(finishNames[:], uint8(f), "finish reason")
}

// UnmarshalText reads a reason name; "" is the zero FinishReason. A name
// this version does not know decodes to FinishUnknown rather than failing.
func (f *FinishReason) UnmarshalText(b []byte) error {
	*f = FinishReason(unmarshalName(finishNames[:], b))
	if *f == 0 && len(b) > 0 {
		*f = FinishUnknown
	}
	return nil
}

// ResponseInfo describes the HTTP response behind a stream. Like
// Response it is a report, not a record: persist Messages, not this. Its
// JSON, for logs, leaves out Header and Trailer.
type ResponseInfo struct {
	ID string `json:"id,omitzero"`
	// Model is the model that actually served the request, when the API
	// reports it.
	Model   string      `json:"model,omitzero"`
	Header  http.Header `json:"-"`
	Trailer http.Header `json:"-"`
	// FinishRaw is the API's own stop reason (stop_reason, finish_reason,
	// stopReason...) as sent, on EventFinish; Finish is its mapping.
	FinishRaw string `json:"finish_raw,omitzero"`
	// FinishMessage explains a finish the API reported as a failure, on
	// EventFinish: Gemini's finishMessage, or fixed text for Converse's
	// malformed_model_output and malformed_tool_use. A malformed finish
	// means the model failed to produce a valid tool call or output; the
	// caller should retry or surface this message. Empty otherwise.
	FinishMessage string `json:"finish_message,omitzero"`
	// Extra holds top-level response members the API sent that fantasy
	// does not model, so they are not silently lost. Each API package's
	// response decoder fills it from the members its typed fields do not
	// carry, and only with Request.CaptureExtra. Values are the raw JSON
	// as sent, copied; null members, empty values and any member whose
	// raw JSON is over 4 KiB are omitted.
	//
	// It is read-only from the library's side: nothing in the library
	// branches on or changes it, and Sanitize (which takes Messages, not
	// ResponseInfos) never sees it. The agent's response clone copies it
	// deeply. ResponseInfo has no equality method; where callers compare
	// it, Extra is part of the value like every other field.
	Extra map[string]jsontext.Value `json:"extra,omitzero"`
}
