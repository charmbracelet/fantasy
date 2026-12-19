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

// Empty is the error for a 200 whose body has nothing in it: a connection
// that closed before it said anything, so retryable, as a stream that ends
// before its first event is. It is the same whatever the Content-Type.
func Empty(api string) *fantasy.Error {
	return &fantasy.Error{Kind: fantasy.ErrTransient, API: api, Message: "empty response body", Cause: io.ErrUnexpectedEOF}
}

// Error reports a reply that failed to decode. An empty body is Empty, a
// read error or a body that ends early is a network error, as it usually
// is one; anything else is the server sending something other than the
// expected JSON, which NotJSON quotes.
func (h *Head) Error(api string, err error) *fantasy.Error {
	if h.rerr == nil && errors.Is(err, io.EOF) { // io.EOF is no value at all
		return Empty(api)
	}
	if h.rerr != nil || errors.Is(err, io.ErrUnexpectedEOF) {
		return transport.NetError(api, err)
	}
	fe := NotJSON(api, h.Snippet())
	fe.Cause = err
	return fe
}

// Framing says how to read a 200 body: as SSE (true) or as one JSON reply.
//
// The content type decides when it names JSON or an event stream. Any
// other type, or none (Codex streams without one), is not trusted: real
// SSE endpoints are served as text/plain, application/octet-stream,
// text/html and application/x-ndjson, and real error pages as the same.
// With sniff set, the first bytes settle it: SSE framing (a comment or a
// known field, after an optional BOM and blank lines) makes it a stream,
// and anything else, JSON or a gateway's HTML page, is a reply, which then
// fails with the body quoted. Without sniff (the caller has its own event
// source) such a type is a reply.
//
// The returned reader must be used in place of body. Sniffing reads no
// more than it needs to decide, so the first event of a stream is not held
// back.
func Framing(h http.Header, body io.Reader, sniff bool) (io.Reader, bool) {
	ct := h.Get("Content-Type")
	if IsEventStream(ct) {
		return body, true
	}
	if !sniff || IsJSON(h) {
		return body, false
	}
	br := bufio.NewReaderSize(body, 512)
	for n := 1; n <= br.Size(); n++ {
		b, err := br.Peek(n)
		if sse, done := sniffSSE(b, err != nil); done {
			return br, sse
		}
		if err != nil {
			break
		}
	}
	return br, false
}

// sniffSSE judges the start of a body: whether it is SSE framing, and
// whether b is enough to say. At the end of the body (eof) an unfinished
// field name is taken for SSE (a stream cut short); an unfinished BOM is not.
func sniffSSE(b []byte, eof bool) (sse, done bool) {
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
