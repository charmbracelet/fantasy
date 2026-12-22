package wire

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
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

// snippetMax is how much of a reply Snippet quotes.
const snippetMax = 200

// Snippet returns the first ~200 bytes of body with control bytes masked,
// and an ellipsis when it was cut.
func Snippet(body []byte) string {
	cut := len(body) >= snippetMax
	if cut {
		body = body[:snippetMax]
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

// Framing says how to read a 200 body: as SSE (true) or as one JSON reply.
//
// The content type decides when it names JSON or an event stream, except
// that with sniff set an event stream whose first byte past any whitespace
// opens a JSON object or array is a reply: no SSE line starts so, and an SSE
// reader would drop the error a gateway sent under the stream's type. Any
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
	typed := IsEventStream(h.Get("Content-Type"))
	if !sniff || IsJSON(h) {
		return body, typed
	}
	br := bufio.NewReaderSize(body, 512)
	for n := 1; n <= br.Size(); n++ {
		b, err := br.Peek(n)
		stream, done := sniffSSE(b, err != nil)
		if typed { // the first byte past any whitespace says; an error comes with fewer than n
			done = err != nil || b[n-1] > ' '
			stream = err != nil || b[n-1] != '{' && b[n-1] != '['
		}
		if done { // always, on an error
			return br, stream
		}
	}
	return br, typed
}
