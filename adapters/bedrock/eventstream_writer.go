package bedrock

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
)

// EventStreamWriter writes eventstream messages with the three headers used
// by ConverseStream events. An I/O error is sticky because a partial frame
// may already have reached the destination.
type EventStreamWriter struct {
	w   *bufio.Writer
	buf []byte
	err error
}

// NewEventStreamWriter returns an eventstream writer writing to w.
func NewEventStreamWriter(w io.Writer) *EventStreamWriter {
	return &EventStreamWriter{w: bufio.NewWriter(w)}
}

// Write frames one event with :event-type, :content-type (application/json),
// and :message-type (event) headers and payload. Validation errors do not
// poison the writer; I/O errors do.
func (s *EventStreamWriter) Write(eventType string, payload []byte) error {
	if s.err != nil {
		return s.err
	}
	for i := range len(eventType) {
		if eventType[i] >= 0x80 {
			return fmt.Errorf("eventstream: event type must be ASCII")
		}
	}
	if len(eventType) > 1<<16-1 {
		return fmt.Errorf("eventstream: event type is %d bytes; maximum is %d", len(eventType), 1<<16-1)
	}

	headersLen, total, err := eventStreamFrameSize(uint64(len(eventType)), uint64(len(payload)))
	if err != nil {
		return err
	}

	buf := s.buf[:0]
	if cap(buf) < total {
		buf = make([]byte, 0, total)
	}
	buf = binary.BigEndian.AppendUint32(buf, uint32(total))
	buf = binary.BigEndian.AppendUint32(buf, uint32(headersLen))
	buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
	buf = appendEventStreamString(buf, ":event-type", eventType)
	buf = appendEventStreamString(buf, ":content-type", "application/json")
	buf = appendEventStreamString(buf, ":message-type", "event")
	buf = append(buf, payload...)
	// frames.next continues the prelude checksum over the prelude CRC,
	// headers, and payload, so the message CRC covers the entire prefix.
	buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
	s.buf = buf

	if _, err := s.w.Write(buf); err != nil {
		s.err = err
		return err
	}
	return nil
}

// Flush writes any buffered bytes. It returns the writer's sticky I/O error,
// if any.
func (s *EventStreamWriter) Flush() error {
	if s.err != nil {
		return s.err
	}
	if err := s.w.Flush(); err != nil {
		s.err = err
		return err
	}
	return nil
}

func eventStreamFrameSize(eventTypeLen, payloadLen uint64) (headersLen, total int, err error) {
	// These are the lengths the reader's parseHeaders consumes. In
	// particular, headers are not padded: parseHeaders would interpret
	// padding as another header, and Bedrock's recorded frames are unaligned.
	const fixedHeaders = 1 + len(":event-type") + 1 + 2 +
		1 + len(":content-type") + 1 + 2 + len("application/json") +
		1 + len(":message-type") + 1 + 2 + len("event")
	if eventTypeLen > uint64(maxMessage-minMessage-fixedHeaders) {
		return 0, 0, fmt.Errorf("eventstream: frame exceeds size limit %d", maxMessage)
	}
	h := uint64(fixedHeaders) + eventTypeLen
	if payloadLen > uint64(maxMessage-minMessage)-h {
		return 0, 0, fmt.Errorf("eventstream: frame exceeds size limit %d", maxMessage)
	}
	return int(h), int(uint64(minMessage) + h + payloadLen), nil
}

func appendEventStreamString(dst []byte, name, value string) []byte {
	dst = append(dst, byte(len(name)))
	dst = append(dst, name...)
	dst = append(dst, typeString)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(value)))
	return append(dst, value...)
}
