package fantasy

import (
	"encoding/json/jsontext"
	"net/http"
)

// EventKind says what an Event carries.
type EventKind uint8

const (
	// EventStart opens the response; Info is set.
	EventStart EventKind = iota + 1
	// EventPartStart opens part Index; Part holds its kind, and for tool
	// calls the ID and Name.
	EventPartStart
	// EventTextDelta, EventReasoningDelta and EventToolInputDelta append
	// Delta to part Index.
	EventTextDelta
	EventReasoningDelta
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

// FinishReason is why the model stopped.
type FinishReason uint8

const (
	// FinishUnknown is a finish this package has no category for: a stop
	// reason it does not know, or one that reports a failure. Read
	// ResponseInfo.FinishRaw and FinishMessage: Gemini's
	// MALFORMED_FUNCTION_CALL and Converse's malformed_tool_use mean the
	// model failed to produce a valid tool call, and the caller should
	// retry or surface the message.
	FinishUnknown FinishReason = iota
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

func (f FinishReason) String() string {
	if int(f) < len(finishNames) {
		return finishNames[f]
	}
	return finishNames[FinishUnknown]
}

// MarshalText writes the reason's name; a value without one is an error.
func (f FinishReason) MarshalText() ([]byte, error) {
	return marshalName(finishNames[:], uint8(f), "finish reason")
}

// UnmarshalText reads a reason name. A name this version does not know
// decodes to FinishUnknown rather than failing.
func (f *FinishReason) UnmarshalText(b []byte) error {
	*f = FinishReason(unmarshalName(finishNames[:], b))
	return nil
}

// ResponseInfo describes the HTTP response behind a stream. Like
// Response it is a report, not a record: persist Messages, not this.
type ResponseInfo struct {
	ID string
	// Model is the model that actually served the request, when the API
	// reports it.
	Model   string
	Header  http.Header
	Trailer http.Header
	// FinishRaw is the API's own stop reason (stop_reason, finish_reason,
	// stopReason...) as sent, on EventFinish; Finish is its mapping.
	FinishRaw string
	// FinishMessage explains a finish the API reported as a failure, on
	// EventFinish: Gemini's finishMessage, or fixed text for Converse's
	// malformed_model_output and malformed_tool_use. A malformed finish
	// means the model failed to produce a valid tool call or output; the
	// caller should retry or surface this message. Empty otherwise.
	FinishMessage string `json:"finish_message,omitzero"`
	// Extra holds top-level response members the API sent that fantasy
	// does not model, so they are not silently lost. Values are the raw
	// JSON as sent, copied; null members, empty values and any member
	// whose raw JSON is over 4 KiB are omitted. It is populated by the
	// response decoders, per API, from members they otherwise skip:
	//
	//   - chatcompletions: unmodeled top-level chunk/reply members, e.g.
	//     service_tier, prompt_filter_results (not id, object, created,
	//     model, system_fingerprint, choices, usage, error or the
	//     per-chunk obfuscation padding).
	//   - responses: unmodeled top-level response members (e.g. background,
	//     created_at, metadata, instructions, tools) plus service_tier and
	//     incomplete_details (not id, object, model, status, output, usage
	//     or error).
	//   - generatecontent: promptFeedback, modelVersion (including a model
	//     name Info.Model also reports) and unmodeled top-level members
	//     (e.g. safetyRatings, createTime, serviceTier when top-level); not
	//     candidates, usageMetadata, responseId or error.
	//   - messages: unmodeled top-level message members (container,
	//     stop_details, diagnostics, ...), unmodeled usage members
	//     (service_tier, inference_geo, speed, cache_creation, ...), and
	//     unmodeled message_delta delta members (stop_details, container,
	//     ...); not id, model, type, role, content, stop_reason,
	//     stop_sequence or usage's typed counts.
	//   - converse: unmodeled top-level reply and stream-event members,
	//     including metadata and messageStop (metrics, trace,
	//     additionalModelResponseFields, performanceConfig, serviceTier,
	//     ...); not output, stopReason or usage, and not the "p" padding.
	//
	// It is read-only from the library's side: nothing in the library
	// branches on or changes it, and Sanitize (which takes Messages, not
	// ResponseInfos) never sees it. The agent's response clone copies it
	// deeply. ResponseInfo has no equality method; where callers compare
	// it, Extra is part of the value like every other field.
	Extra map[string]jsontext.Value `json:"extra,omitzero"`
}
