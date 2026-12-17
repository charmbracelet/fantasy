package fantasy

import "net/http"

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
	// EventFinish ends the response; Finish is set, and Info may carry
	// trailers.
	EventFinish
)

// Event is one item of a model stream. It is a plain struct so that
// streaming a delta does not allocate.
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

func (f FinishReason) MarshalText() ([]byte, error) { return []byte(f.String()), nil }

func (f *FinishReason) UnmarshalText(b []byte) error {
	return unmarshalName(finishNames[:], b, (*uint8)(f), "finish reason")
}

// ResponseInfo describes the HTTP response behind a stream.
type ResponseInfo struct {
	ID string
	// Model is the model that actually served the request, when the API
	// reports it.
	Model   string
	Header  http.Header
	Trailer http.Header
}
