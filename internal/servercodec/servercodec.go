// Package servercodec holds the helpers the api packages' server-direction
// stream and response encoders share: rune-tail carrying between deltas,
// terminal state, flushing, id generation and small JSON predicates. It is
// server-only; client code must not import it, so a client binary never
// links an encoder's machinery.
package servercodec

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"
)

// SplitRuneTail splits s before an incomplete trailing UTF-8 sequence, if
// any, so the caller can prepend the next delta's bytes.
func SplitRuneTail(s string) (head, tail string) {
	n := len(s)
	if n == 0 || s[n-1] < 0x80 {
		return s, ""
	}
	for i := n - 1; i >= 0 && i >= n-4; i-- {
		b := s[i]
		if b < 0x80 {
			return s, ""
		}
		if b&0xC0 == 0x80 {
			continue
		}
		var need int
		switch {
		case b >= 0xF0 && b <= 0xF4:
			need = 4
		case b >= 0xE0:
			need = 3
		case b >= 0xC2:
			need = 2
		default:
			return s, ""
		}
		if n-i < need {
			for j := i + 1; j < n; j++ {
				if s[j]&0xC0 != 0x80 {
					return s, ""
				}
			}
			return s[:i], s[i:]
		}
		return s, ""
	}
	return s, ""
}

// ValidUTF8 replaces each invalid byte with U+FFFD the way jsonw quotes a
// string, so a count of what was sent counts the bytes a client decodes
// rather than the raw bytes a replacement expands.
func ValidUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b []byte
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			b = append(b, "\uFFFD"...)
		} else {
			b = append(b, s[:n]...)
		}
		s = s[n:]
	}
	return string(b)
}

// Carry holds the leading bytes of a rune cut at the end of one part's last
// delta, so its next delta completes them instead of both halves becoming
// U+FFFD. Each part carries its own, so interleaved parts never mix runes.
// The zero value holds nothing.
type Carry struct {
	b []byte
}

// Push prepends the held tail to s and holds the new incomplete trailing
// sequence, if any. It returns what is safe to write now.
func (c *Carry) Push(s string) string {
	if len(c.b) > 0 {
		s = string(c.b) + s
		c.b = c.b[:0]
	}
	head, tail := SplitRuneTail(s)
	if tail != "" {
		c.b = append(c.b, tail...)
	}
	return head
}

// Held returns and clears the held bytes, for a boundary that cannot
// complete them: they go out as they are, as the delta they came from would
// have written them.
func (c *Carry) Held() string {
	if len(c.b) == 0 {
		return ""
	}
	s := string(c.b)
	c.b = c.b[:0]
	return s
}

// Complete is Held at a part's end, where full is the part's whole content
// and sent is what was already streamed: full supplies the rest of a held
// rune, so those bytes are dropped rather than written as a replacement and
// then again ahead of it.
func (c *Carry) Complete(full string, sent int) string {
	if len(full) > sent {
		c.b = c.b[:0]
		return ""
	}
	return c.Held()
}

// Flusher probes a writer once for its flush methods. sse.Writer already
// flushes a Flush()-style writer after each event; the error-returning
// variant is the encoder's to call after every event as well.
type Flusher struct {
	flusher  interface{ Flush() }
	flushErr interface{ Flush() error }
	// wrapped marks a flusher found through an Unwrap chain rather than
	// on w itself: sse.Writer only flushes w directly, so AfterEvent must
	// flush this one too.
	wrapped bool
}

// NewFlusher probes w for Flush() and Flush() error. A tracked writer that
// only implements Write and Unwrap (the http.ResponseController pattern)
// is unwrapped, through Unwrap() http.ResponseWriter or Unwrap() io.Writer,
// until a flush method is found. The walk is bounded so a cyclic chain
// cannot loop forever.
func NewFlusher(w io.Writer) Flusher {
	f := Flusher{}
	f.flusher, _ = w.(interface{ Flush() })
	f.flushErr, _ = w.(interface{ Flush() error })
	if f.flusher != nil || f.flushErr != nil {
		return f
	}
	for range 16 {
		switch u := w.(type) {
		case interface{ Unwrap() http.ResponseWriter }:
			w = u.Unwrap()
		case interface{ Unwrap() io.Writer }:
			w = u.Unwrap()
		default:
			return f
		}
		if w == nil {
			return f
		}
		f.flusher, _ = w.(interface{ Flush() })
		f.flushErr, _ = w.(interface{ Flush() error })
		if f.flusher != nil || f.flushErr != nil {
			f.wrapped = true
			return f
		}
	}
	return f
}

// Flush flushes w when it supports either method, preferring the one that
// reports an error.
func (f Flusher) Flush() error {
	if f.flushErr != nil {
		return f.flushErr.Flush()
	}
	if f.flusher != nil {
		f.flusher.Flush()
	}
	return nil
}

// AfterEvent flushes w only when its Flush reports an error, for a writer
// that sse.Writer does not flush itself. A flusher found through Unwrap is
// flushed here even without an error: sse.Writer never sees it. A directly
// flushable w is not flushed twice.
func (f Flusher) AfterEvent() error {
	if f.flushErr != nil {
		return f.flushErr.Flush()
	}
	if f.wrapped && f.flusher != nil {
		f.flusher.Flush()
	}
	return nil
}

// State is an encoder's terminal state. A stream ends once: after the
// terminal event or the error that ended it, nothing more may be written.
type State uint8

const (
	// Open is a stream that still takes events.
	Open State = iota
	// Failed is a stream that ended with an error.
	Failed
	// Finished is a stream that wrote its terminal event.
	Finished
)

// The errors of an ended stream, unwrapped by Err.
var (
	ErrStreamFailed   = errors.New("stream already failed")
	ErrStreamFinished = errors.New("stream already finished")
)

type stateError struct {
	api string
	err error
}

func (e stateError) Error() string { return e.api + ": " + e.err.Error() }
func (e stateError) Unwrap() error { return e.err }

// Err is the error of a call on an ended stream, named by api, or nil while
// the stream is open.
func (s State) Err(api string) error {
	switch s {
	case Failed:
		return stateError{api: api, err: ErrStreamFailed}
	case Finished:
		return stateError{api: api, err: ErrStreamFinished}
	}
	return nil
}

// NewID is id, or a generated one with the API's prefix: 16 random bytes,
// hex, or URL-safe base64 for an API that spells its ids that way. Entropy
// failure is exceptionally rare; a timestamp still makes a valid id shape
// and keeps id generation infallible.
func NewID(prefix, id string, base64url bool) string {
	if id != "" {
		return id
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		if base64url {
			return prefix + base64.RawURLEncoding.EncodeToString(b[:])
		}
		return prefix + hex.EncodeToString(b[:])
	}
	return prefix + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// IsObject reports whether v is a valid JSON object, the only shape a
// provider block or item can be written back as.
func IsObject(v jsontext.Value) bool {
	return v.Kind() == '{' && v.IsValid()
}

// IsEmptyObject reports whether v is an object with no members. v is valid
// JSON from a decoder, so only whitespace can sit between the braces of an
// empty one ({ } is as empty as {}).
func IsEmptyObject(v jsontext.Value) bool {
	if v.Kind() != '{' {
		return false
	}
	for _, c := range v[1 : len(v)-1] {
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return false
		}
	}
	return true
}
