package jsonw

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// IsJSON reports whether h's Content-Type is application/json, parameters
// aside. Media types are case-insensitive. Parsed by hand:
// mime.ParseMediaType adds ~15 KiB.
func IsJSON(h http.Header) bool {
	mt, _, _ := strings.Cut(h.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(mt), "application/json")
}

// IsEventStream reports whether a Content-Type value names an SSE body:
// text/event-stream, or a structured-syntax type ending in +event-stream.
// Parameters are ignored and media types are case-insensitive. Clients
// read a 200 body as SSE only when this holds and as one JSON reply
// otherwise, so a text/plain or text/html answer is quoted, not misread
// as an empty stream.
func IsEventStream(contentType string) bool {
	mt, _, _ := strings.Cut(contentType, ";")
	mt = strings.TrimSpace(mt)
	if strings.EqualFold(mt, "text/event-stream") {
		return true
	}
	return len(mt) > len("+event-stream") && strings.EqualFold(mt[len(mt)-len("+event-stream"):], "+event-stream")
}

// headMax is how much of a reply Head keeps.
const headMax = 200

// Head wraps a reply body and remembers its first bytes, so a reply that
// fails to decode can be quoted in the error: a gateway's HTML page is
// diagnosable only if the error shows it.
type Head struct {
	R    io.Reader
	b    [headMax]byte
	n    int
	rerr error // the first read error other than EOF
}

func (h *Head) Read(p []byte) (int, error) {
	n, err := h.R.Read(p)
	if err != nil && err != io.EOF && h.rerr == nil {
		h.rerr = err
	}
	if h.n < headMax {
		h.n += copy(h.b[h.n:], p[:n])
	}
	return n, err
}

// Snippet returns what Head saw of the body, as text safe to put in an
// error message.
func (h *Head) Snippet() string { return Snippet(h.b[:h.n]) }

// Snippet returns the first ~200 bytes of body with control bytes masked,
// and an ellipsis when it was cut.
func Snippet(body []byte) string {
	cut := len(body) >= headMax
	if cut {
		body = body[:headMax]
	}
	b := bytes.TrimSpace(body)
	out := make([]byte, 0, len(b)+3)
	for _, c := range b {
		if c < ' ' && c != '\n' && c != '\t' || c == 0x7f {
			c = '?' // a binary body must not garble a terminal or log
		}
		out = append(out, c)
	}
	if cut {
		out = append(out, "..."...)
	}
	return string(out)
}

// NotJSON is the error for a 200 reply that cannot be read as JSON,
// quoting the start of the body so a gateway's HTML page can be told from
// a refusal. It is not retryable: the server answered, with something else.
func NotJSON(api, body string) *fantasy.Error {
	return &fantasy.Error{Kind: fantasy.ErrUnknown, API: api, Message: "reply is not valid JSON: " + body, Body: []byte(body)}
}

// Error reports a reply that failed to decode. A read error or a body that
// ends early is a network error, as it usually is one; anything else is
// the server sending something other than the expected JSON, which NotJSON
// quotes.
func (h *Head) Error(api string, err error) *fantasy.Error {
	if h.rerr != nil || errors.Is(err, io.ErrUnexpectedEOF) {
		return transport.NetError(api, err)
	}
	fe := NotJSON(api, h.Snippet())
	fe.Cause = err
	return fe
}

// Framing says how to read a 200 body: as SSE (true) or as one JSON reply.
// The content type decides, so text/plain and text/html are replies, which
// then fail with the body quoted instead of becoming an empty stream.
//
// The one exception is a response with no Content-Type at all: Codex
// streams that way. With sniff set, its first bytes settle it: only SSE
// framing makes it a stream, and anything else, JSON or a gateway's HTML
// page, is a reply. The returned reader must be used in place of body.
func Framing(h http.Header, body io.Reader, sniff bool) (io.Reader, bool) {
	ct := h.Get("Content-Type")
	if ct != "" || !sniff {
		return body, IsEventStream(ct)
	}
	br := bufio.NewReaderSize(body, 512)
	b, _ := br.Peek(1)
	if len(b) == 0 {
		return br, false
	}
	switch b[0] {
	case ':':
		return br, true
	case 0xef, 'd', 'e', 'i', 'r': // a BOM, or a field name's first letter
		// Enough to tell a field from a word: a BOM and the longest
		// name with its colon. Fewer only at the end of the body.
		b, _ = br.Peek(3 + len("retry:"))
		return br, looksLikeSSE(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")))
	}
	return br, false
}

// looksLikeSSE reports whether b, the start of a body, can be SSE framing:
// a comment, or a known field name that is still being spelled or is
// followed by its colon or line end.
func looksLikeSSE(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	if b[0] == ':' {
		return true
	}
	for _, f := range [...]string{"data", "event", "id", "retry"} {
		if len(b) <= len(f) {
			if strings.HasPrefix(f, string(b)) {
				return true
			}
		} else if string(b[:len(f)]) == f && (b[len(f)] == ':' || b[len(f)] == '\r' || b[len(f)] == '\n') {
			return true
		}
	}
	return false
}
