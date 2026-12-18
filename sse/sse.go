// Package sse reads and writes Server-Sent Events.
package sse

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
)

// ErrTooLarge reports an event or line bigger than Reader.MaxEvent: a
// stream that never ends an event is treated as hostile rather than
// buffered without bound.
var ErrTooLarge = errors.New("sse: event exceeds the size limit")

// ErrNewline reports an event name or data containing a newline, which
// Writer.Event refuses because it would end the line and start another
// event.
var ErrNewline = errors.New("sse: event contains a newline")

// DefaultMaxEvent is the limit used when Reader.MaxEvent is zero. It is
// far above any legitimate provider event (the largest recorded ones are
// hundreds of KiB) yet small enough that a hostile stream is rejected
// before it can exhaust memory.
const DefaultMaxEvent = 32 << 20

// Reader yields events from an SSE stream without copying. Event and Data
// are only valid until the next call to Next.
type Reader struct {
	// Comments makes Next stop at comment lines between events too, so a
	// consumer can see keepalives: Comment reports true, Event is empty
	// and Data holds the line after the colon. Set it before the first
	// Next. A comment inside an event is still skipped.
	Comments bool
	// MaxEvent caps one event's data, and any single line, in bytes; zero
	// means DefaultMaxEvent. Next reports ErrTooLarge past it.
	MaxEvent int

	comment  bool
	overflow bool
	max      int
	r        *bufio.Reader
	event    []byte
	data     []byte
	long     []byte
	err      error
}

// NewReader returns a Reader over r.
func NewReader(r io.Reader) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, 4<<10), max: DefaultMaxEvent}
}

// Event is the current event's name, empty for unnamed events.
func (s *Reader) Event() []byte { return s.event }

// Data is the current event's data; multiple data lines are joined by \n.
func (s *Reader) Data() []byte { return s.data }

// Err is the error that stopped Next, or nil at a clean end of stream.
func (s *Reader) Err() error {
	if s.overflow {
		return ErrTooLarge
	}
	if errors.Is(s.err, io.EOF) {
		return nil
	}
	return s.err
}

// Comment reports whether the current event is a comment line, which
// only happens with Comments set. It implements Commenter.
func (s *Reader) Comment() bool { return s.comment }

// Next advances to the next event that carries data. Retry and id fields
// are skipped, and comments unless Comments is set.
func (s *Reader) Next() bool {
	if s.overflow {
		return false
	}
	s.event, s.data = s.event[:0], s.data[:0]
	s.comment = false
	if s.MaxEvent > 0 {
		s.max = s.MaxEvent
	}
	hasData := false
	for {
		line, err := s.readLine()
		if err != nil {
			s.err = err
			return hasData // flush a final unterminated event
		}
		if len(line) == 0 {
			if hasData {
				return true
			}
			s.event = s.event[:0]
			continue
		}
		if line[0] == ':' {
			if s.Comments && !hasData && len(s.event) == 0 {
				s.data = append(s.data, line[1:]...)
				s.comment = true
				return true
			}
			continue
		}
		if len(line) > s.max-len(s.data) {
			s.overflow = true
			return false
		}
		var field, value []byte
		if i := bytes.IndexByte(line, ':'); i >= 0 {
			field, value = line[:i], line[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		} else {
			field = line
		}
		switch string(field) {
		case "event":
			s.event = append(s.event[:0], value...)
		case "data":
			if hasData {
				s.data = append(s.data, '\n')
			}
			s.data = append(s.data, value...)
			hasData = true
		}
	}
}

// readLine returns one line without its \n or \r\n.
func (s *Reader) readLine() ([]byte, error) {
	line, err := s.r.ReadSlice('\n')
	if err == bufio.ErrBufferFull {
		s.long = append(s.long[:0], line...)
		for err == bufio.ErrBufferFull {
			line, err = s.r.ReadSlice('\n')
			s.long = append(s.long, line...)
			if len(s.long) > s.max {
				s.overflow = true
				return nil, io.EOF
			}
		}
		line = s.long
	}
	if len(line) == 0 && err != nil {
		return nil, err
	}
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	return line, nil
}

// Writer writes SSE events, flushing after each one when w supports it.
type Writer struct {
	w   io.Writer
	f   interface{ Flush() }
	buf []byte
}

// NewWriter returns a Writer over w.
func NewWriter(w io.Writer) *Writer {
	f, _ := w.(interface{ Flush() })
	return &Writer{w: w, f: f}
}

// Event writes one event. An empty name writes an unnamed event. A
// newline in name or data would start a second event, so Event writes
// nothing and returns ErrNewline for it; JSON from encoding/json never
// contains one.
func (w *Writer) Event(name string, data []byte) error {
	if strings.ContainsAny(name, "\r\n") || bytes.IndexAny(data, "\r\n") >= 0 {
		return ErrNewline
	}
	b := w.buf[:0]
	if name != "" {
		b = append(append(append(b, "event: "...), name...), '\n')
	}
	b = append(append(append(b, "data: "...), data...), "\n\n"...)
	w.buf = b
	return w.write(b)
}

// Comment writes a comment line, useful as a keepalive.
func (w *Writer) Comment(text string) error {
	w.buf = append(append(append(w.buf[:0], ": "...), text...), "\n\n"...)
	return w.write(w.buf)
}

func (w *Writer) write(b []byte) error {
	if _, err := w.w.Write(b); err != nil {
		return err
	}
	if w.f != nil {
		w.f.Flush()
	}
	return nil
}

// Source is a stream of events. *Reader is one; adapters supply others,
// such as a decoder for AWS eventstream framing.
//
// Source never grows: anything more a source can do comes as an optional
// interface, found by a type assertion (and through an Unwrap() Source
// method on wrappers), so existing implementations keep compiling.
type Source interface {
	Next() bool
	Event() []byte
	Data() []byte
	Err() error
}

// Commenter is an optional Source extension for sources that can report
// SSE comment lines, which servers send as keepalives. Comment reports
// whether the current event is one; consumers emit
// fantasy.EventKeepalive for it and otherwise ignore it.
type Commenter interface {
	Comment() bool
}

var (
	_ Source    = (*Reader)(nil)
	_ Commenter = (*Reader)(nil)
)
