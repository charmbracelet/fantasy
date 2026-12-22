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
type EventStreamWriter struct{ w *eventstream.Writer }

// NewEventStreamWriter returns an eventstream writer writing to w.
func NewEventStreamWriter(w io.Writer) *EventStreamWriter {
	return &EventStreamWriter{eventstream.NewWriter(w)}
}

// Write frames one event with :event-type, :content-type (application/json),
// and :message-type (event) headers and payload, into a buffer that Flush
// writes out. Validation errors do not poison the writer; I/O errors do.
func (s *EventStreamWriter) Write(eventType string, payload []byte) error {
	return s.w.Write(eventType, payload)
}

// WriteException frames one mid-stream exception with :exception-type,
// :content-type (application/json), and :message-type (exception) headers
// and payload, as a ConverseStream failure uses. Validation errors do not
// poison the writer; I/O errors do.
func (s *EventStreamWriter) WriteException(exceptionType string, payload []byte) error {
	return s.w.WriteException(exceptionType, payload)
}

// Flush writes any buffered bytes. It returns the writer's sticky I/O error,
// if any.
func (s *EventStreamWriter) Flush() error { return s.w.Flush() }
