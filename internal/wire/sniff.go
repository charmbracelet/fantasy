package wire

import (
	"bytes"
	"strings"
)

// sniffSSE judges the start of a body: whether it is SSE framing, and
// whether b is enough to say. A caller that cannot trust the Content-Type
// peeks a byte at a time until done, so a live stream's first event is not
// held back waiting for more bytes.
//
// SSE framing is a comment or a known field (data, event, id, retry),
// after an optional BOM and blank lines. At the end of the body (eof) an
// unfinished field name is taken for SSE (a stream cut short); an
// unfinished BOM is not.
func sniffSSE(b []byte, eof bool) (stream, done bool) {
	const bom = "\xef\xbb\xbf"
	if len(b) < len(bom) && bytes.HasPrefix([]byte(bom), b) {
		return false, eof
	}
	b = bytes.TrimPrefix(b, []byte(bom))
	for len(b) > 0 && (b[0] == '\n' || b[0] == '\r') { // blank lines
		b = b[1:]
	}
	if len(b) == 0 {
		return false, eof
	}
	if b[0] == ':' {
		return true, true
	}
	undecided := false
	for _, f := range [...]string{"data", "event", "id", "retry"} {
		switch {
		case len(b) < len(f) && strings.HasPrefix(f, string(b)):
			undecided = true
		case len(b) == len(f) && string(b) == f:
			undecided = true
		case len(b) > len(f) && string(b[:len(f)]) == f:
			c := b[len(f)]
			return c == ':' || c == '\r' || c == '\n', true
		}
	}
	// An unfinished field name at the end of the body is a stream cut
	// short, which is retryable as one.
	return undecided && eof, !undecided || eof
}
