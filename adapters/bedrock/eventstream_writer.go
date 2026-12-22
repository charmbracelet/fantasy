package bedrock

import (
	"io"

	"charm.land/fantasy/v2/internal/eventstream"
)

// EventStreamWriter writes eventstream messages with the three headers of
// Bedrock's streaming replies. An I/O error is sticky because a partial
// frame may already have reached the destination.
//
// A server answering in the Converse API does not need it:
// converse.NewStreamEncoder writes the same framing itself.
type EventStreamWriter = eventstream.Writer

// NewEventStreamWriter returns an eventstream writer writing to w.
func NewEventStreamWriter(w io.Writer) *EventStreamWriter { return eventstream.NewWriter(w) }
