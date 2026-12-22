package eventstream

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"slices"
)

// Kind is the kind of message a server sends.
type Kind uint8

const (
	// Event is an event, named by its :event-type header.
	Event Kind = iota
	// Exception is an error that ends the stream, named by its
	// :exception-type header.
	Exception
)

// headers returns the message's :message-type and the header that holds
// its type.
func (k Kind) headers() (messageType, typeHeader string) {
	if k == Exception {
		return "exception", ":exception-type"
	}
	return "event", ":event-type"
}

// Append appends one message to dst, with the three headers of
// ConverseStream messages: the :event-type or :exception-type typ,
// :content-type application/json, and :message-type. A typ that is not
// ASCII or a message over MaxMessage is an error, and dst is returned as it
// was.
func Append(dst []byte, kind Kind, typ string, payload []byte) ([]byte, error) {
	for i := range len(typ) {
		if typ[i] >= 0x80 {
			return dst, fmt.Errorf("eventstream: %s must be ASCII", kind)
		}
	}
	if len(typ) > 1<<16-1 {
		return dst, fmt.Errorf("eventstream: %s is %d bytes; maximum is %d", kind, len(typ), 1<<16-1)
	}
	messageType, typeHeader := kind.headers()
	headersLen, total, err := frameSize(typeHeader, messageType, uint64(len(typ)), uint64(len(payload)))
	if err != nil {
		return dst, err
	}
	start := len(dst)
	dst = slices.Grow(dst, total)
	dst = binary.BigEndian.AppendUint32(dst, uint32(total))      //nolint:gosec // bounded by frameSize
	dst = binary.BigEndian.AppendUint32(dst, uint32(headersLen)) //nolint:gosec // bounded by frameSize
	dst = binary.BigEndian.AppendUint32(dst, crc32.ChecksumIEEE(dst[start:]))
	dst = appendString(dst, typeHeader, typ)
	dst = appendString(dst, ":content-type", "application/json")
	dst = appendString(dst, ":message-type", messageType)
	dst = append(dst, payload...)
	// Reader.Next continues the prelude checksum over the prelude CRC,
	// headers, and payload, so the message CRC covers the entire prefix.
	return binary.BigEndian.AppendUint32(dst, crc32.ChecksumIEEE(dst[start:])), nil
}

// String names the header that holds the type, for errors.
func (k Kind) String() string {
	if k == Exception {
		return "exception type"
	}
	return "event type"
}

// Writer writes messages to a buffered writer. An I/O error is sticky
// because a partial frame may already have reached the destination.
type Writer struct {
	w   *bufio.Writer
	buf []byte
	err error
}

// NewWriter returns a Writer writing to w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: bufio.NewWriter(w)}
}

// Write frames one event with :event-type, :content-type (application/json),
// and :message-type (event) headers and payload. Validation errors do not
// poison the writer; I/O errors do.
func (s *Writer) Write(eventType string, payload []byte) error {
	return s.write(Event, eventType, payload)
}

// WriteException frames one mid-stream exception with :exception-type,
// :content-type (application/json), and :message-type (exception) headers
// and payload, as a ConverseStream failure uses. Validation errors do not
// poison the writer; I/O errors do.
func (s *Writer) WriteException(exceptionType string, payload []byte) error {
	return s.write(Exception, exceptionType, payload)
}

func (s *Writer) write(kind Kind, typ string, payload []byte) error {
	if s.err != nil {
		return s.err
	}
	buf, err := Append(s.buf[:0], kind, typ, payload)
	if err != nil {
		return err
	}
	s.buf = buf
	_, s.err = s.w.Write(buf)
	return s.err
}

// Flush writes any buffered bytes. It returns the writer's sticky I/O error,
// if any.
func (s *Writer) Flush() error {
	if s.err == nil {
		s.err = s.w.Flush()
	}
	return s.err
}

// frameSize is the header and total size of a message with the type header
// typeHeader, the message type messageType (both written with :content-type
// application/json), a type value of typeLen bytes and a payload of
// payloadLen bytes.
func frameSize(typeHeader, messageType string, typeLen, payloadLen uint64) (headersLen, total int, err error) {
	// These are the lengths parseHeaders consumes. In particular, headers
	// are not padded: parseHeaders would interpret padding as another
	// header, and Bedrock's recorded frames are unaligned.
	fixedHeaders := 1 + len(typeHeader) + 1 + 2 +
		1 + len(":content-type") + 1 + 2 + len("application/json") +
		1 + len(":message-type") + 1 + 2 + len(messageType)
	if typeLen > uint64(MaxMessage-minMessage-fixedHeaders) { //nolint:gosec // a small positive constant
		return 0, 0, fmt.Errorf("eventstream: frame exceeds size limit %d", MaxMessage)
	}
	h := uint64(fixedHeaders) + typeLen
	if payloadLen > uint64(MaxMessage-minMessage)-h {
		return 0, 0, fmt.Errorf("eventstream: frame exceeds size limit %d", MaxMessage)
	}
	return int(h), int(uint64(minMessage) + h + payloadLen), nil //nolint:gosec // both checked against MaxMessage
}

func appendString(dst []byte, name, value string) []byte {
	dst = append(dst, byte(len(name))) //nolint:gosec // names are short constants
	dst = append(dst, name...)
	dst = append(dst, TypeString)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(value))) //nolint:gosec // Append checks the length
	return append(dst, value...)
}
