// Package sse reads and writes Server-Sent Events.
package sse

import (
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
	skipLF   bool // a \r ended the last line; swallow a \n that follows
	started  bool // the first line has been returned (BOM check done)
	max      int
	src      io.Reader
	buf      []byte
	r, w     int // unread bytes are buf[r:w]
	rerr     error
	event    []byte
	data     []byte
	long     []byte
	err      error
}

// NewReader returns a Reader over r.
func NewReader(r io.Reader) *Reader {
	return &Reader{src: r, buf: make([]byte, 4<<10), max: DefaultMaxEvent}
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
			if s.overflow {
				return false
			}
			if errors.Is(err, io.EOF) {
				// The spec drops an event the stream ends in the middle of.
				// This deliberately dispatches it instead: servers do end
				// with "data: [DONE]" and no blank line, and a clean EOF
				// means the peer finished writing.
				return hasData
			}
			// A transport error (reset, truncated body) is not an end:
			// the partial event may be cut anywhere, so it is dropped and
			// Err reports the failure for the caller to classify.
			s.event, s.data = s.event[:0], s.data[:0]
			return false
		}
		if len(line) > s.max {
			s.overflow = true
			return false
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
			if len(line) > s.max-len(s.data) { // only data adds up
				s.overflow = true
				return false
			}
			if hasData {
				s.data = append(s.data, '\n')
			}
			s.data = append(s.data, value...)
			hasData = true
		}
	}
}

// readLine returns one line without its terminator: \n, \r\n or a lone
// \r, as the spec requires. The line is valid until the next call. A
// non-EOF read error discards the partial line and is returned; at EOF an
// unterminated last line is still returned, and the next call reports EOF.
func (s *Reader) readLine() ([]byte, error) {
	s.long = s.long[:0]
	if s.skipLF {
		// The previous line ended in a \r that was the last buffered
		// byte; a \n right after it belongs to that terminator. Looking
		// now rather than then keeps the previous event from waiting on
		// the next read.
		if s.r == s.w {
			s.r, s.w = 0, 0
		}
		for s.r == s.w && s.rerr == nil {
			s.fill()
		}
		if s.r < s.w && s.buf[s.r] == '\n' {
			s.r++
		}
		s.skipLF = false
	}
	from := s.r
	for {
		if i := indexEOL(s.buf[from:s.w]); i >= 0 {
			i += from
			line := s.buf[s.r:i]
			if s.buf[i] == '\r' && i+1 == s.w {
				s.skipLF = true
			} else if s.buf[i] == '\r' && s.buf[i+1] == '\n' {
				i++
			}
			s.r = i + 1
			if len(s.long) > 0 {
				s.long = append(s.long, line...)
				line = s.long
				if len(line) > s.max {
					s.overflow = true
					return nil, io.EOF
				}
			}
			return s.first(line), nil
		}
		if s.rerr != nil {
			if !errors.Is(s.rerr, io.EOF) || s.r == s.w && len(s.long) == 0 {
				s.r, s.w = 0, 0
				return nil, s.rerr
			}
			line := append(s.long, s.buf[s.r:s.w]...)
			s.long, s.r, s.w = line, 0, 0
			return s.first(line), nil
		}
		if s.r == 0 && s.w == len(s.buf) {
			s.long = append(s.long, s.buf...)
			if len(s.long) > s.max {
				s.overflow = true
				return nil, io.EOF
			}
			s.w = 0
		} else if s.r > 0 {
			s.w = copy(s.buf, s.buf[s.r:s.w])
			s.r = 0
		}
		from = s.w
		s.fill()
	}
}

// first strips a UTF-8 byte order mark from the stream's first line.
func (s *Reader) first(line []byte) []byte {
	if !s.started {
		s.started = true
		line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf"))
	}
	return line
}

// fill reads more into the buffer, recording a read error in rerr.
func (s *Reader) fill() {
	for range 100 {
		n, err := s.src.Read(s.buf[s.w:])
		s.w += n
		if err != nil {
			s.rerr = err
			return
		}
		if n > 0 {
			return
		}
	}
	s.rerr = io.ErrNoProgress
}

// indexEOL finds the first \n or \r.
func indexEOL(b []byte) int {
	i := bytes.IndexByte(b, '\n')
	if i >= 0 {
		b = b[:i]
	}
	if j := bytes.IndexByte(b, '\r'); j >= 0 {
		return j
	}
	return i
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

// Comment writes a comment line, useful as a keepalive. A newline in text
// would end the comment and start another line or event, so Comment writes
// nothing and returns ErrNewline for it.
func (w *Writer) Comment(text string) error {
	if strings.ContainsAny(text, "\r\n") {
		return ErrNewline
	}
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
