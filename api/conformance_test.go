package api_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/transport"
)

// TestCutMidFirstEventIsTransient: a connection that dies in the middle of
// the first event's data line must end the stream with a retryable network
// error. The cut line used to be decoded as if complete, so every API
// reported a non-retryable "malformed stream chunk" instead.
func TestCutMidFirstEventIsTransient(t *testing.T) {
	for _, api := range apis {
		full := streamBody(api)
		cut := strings.Index(full, "data: ") + len("data: {\"")
		body := full[:cut]
		for _, cause := range []error{io.ErrUnexpectedEOF, io.ErrClosedPipe} {
			hc := &http.Client{Transport: rtBody{ctype: "text/event-stream", body: func() io.ReadCloser {
				return io.NopCloser(&errAfter{s: body, err: cause})
			}}}
			r := runModel(sseModel(api, "http://example.invalid", hc))
			if k := fantasy.KindOf(r.err); k != fantasy.ErrTransient {
				t.Errorf("%s cut by %v: kind %v, want transient: %v", api, cause, k, r.err)
			}
			if len(r.events) != 0 && api != "converse" && api != "messages" {
				t.Errorf("%s: %d events from a stream cut inside its first event", api, len(r.events))
			}
		}
	}
}

// TestCutAfterEventsIsTransient: the same cut later in the stream, after
// whole events were delivered, ends in a transient error too.
func TestCutAfterEventsIsTransient(t *testing.T) {
	for _, api := range apis {
		full := streamBody(api)
		first := strings.Index(full, "\n\n") + 2
		cut := first + strings.Index(full[first:], "data: ") + len("data: {\"")
		hc := &http.Client{Transport: rtBody{ctype: "text/event-stream", body: func() io.ReadCloser {
			return io.NopCloser(&errAfter{s: full[:cut], err: io.ErrUnexpectedEOF})
		}}}
		r := runModel(sseModel(api, "http://example.invalid", hc))
		if k := fantasy.KindOf(r.err); k != fantasy.ErrTransient {
			t.Errorf("%s: kind %v, want transient: %v", api, k, r.err)
		}
	}
}

// TestDropBeforeOutputIsRetried: a real connection that closes mid-chunk
// inside the first event, before any output, is a network failure and
// WithRetry tries again.
func TestDropBeforeOutputIsRetried(t *testing.T) {
	for _, api := range apis {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			io.Copy(io.Discard, r.Body)
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			partial := "data: {\"id\":\"c\",\"object\":\"chat.compl"
			fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", len(partial), partial)
			buf.Flush()
		}))
		m := fantasy.Wrap(sseModel(api, srv.URL, nil), fantasy.WithRetry(fantasy.RetryPolicy{Attempts: 3, Delay: time.Millisecond}))
		r := runModel(m)
		srv.Close()
		if n := hits.Load(); n < 2 {
			t.Errorf("%s: %d request(s); a drop before any output was not retried: %v", api, n, r.err)
		}
		if k := fantasy.KindOf(r.err); k != fantasy.ErrTransient {
			t.Errorf("%s: final kind %v: %v", api, k, r.err)
		}
	}
}

// TestContentTypeDecidesFraming: only an event stream is read as SSE; any
// other 200 body is one JSON reply, so a quota error served as text/plain
// is that error, not an "empty stream", and a gateway's HTML page is
// quoted in the error.
func TestContentTypeDecidesFraming(t *testing.T) {
	for _, api := range apis {
		for _, ct := range []string{"text/plain", "text/plain; charset=utf-8", "application/problem+json", "application/json", "text/html", "application/octet-stream", ""} {
			e := errorBodies[api]
			r := run(t, api, ct, e.body)
			if r.err == nil || fantasy.KindOf(r.err) != e.kind {
				t.Errorf("%s %q: error body gave kind %v (want %v): %v", api, ct, fantasy.KindOf(r.err), e.kind, r.err)
			}
			if r := run(t, api, ct, replyBody[api]); !r.finished() {
				t.Errorf("%s %q: JSON reply did not finish: %v", api, ct, r.err)
			}
			const page = "<html><body><h1>502 Bad Gateway</h1></body></html>"
			r = run(t, api, ct, page)
			if r.err == nil || !strings.Contains(r.err.Error(), "<html") {
				t.Errorf("%s %q: html page not quoted: %v", api, ct, r.err)
			}
			if fantasy.KindOf(r.err) == fantasy.ErrTransient && ct != "" {
				t.Errorf("%s %q: html reply classified as transient: %v", api, ct, r.err)
			}
		}
	}
}

// TestEventStreamTypes: text/event-stream in any case, with parameters,
// is SSE. A missing Content-Type is read by its first bytes (Codex sends
// SSE without one): SSE framing is a stream, JSON or HTML a reply.
func TestEventStreamTypes(t *testing.T) {
	for _, api := range apis {
		for _, ct := range []string{"text/event-stream", "Text/Event-Stream; charset=utf-8", " text/event-stream ;x=y", "application/x.vendor+event-stream"} {
			if r := runSSE(t, api, ct, streamBody(api)); !r.finished() {
				t.Errorf("%s %q: stream did not finish: %v", api, ct, r.err)
			}
		}
		if api == "converse" {
			continue // no SSE of its own; the adapter picks the framing
		}
		if r := runSSE(t, api, "", streamBody(api)); !r.finished() {
			t.Errorf("%s: SSE without a content type did not finish: %v", api, r.err)
		}
		r := runSSE(t, api, "", " <html>502</html>")
		if r.err == nil || !strings.Contains(r.err.Error(), "<html>502") {
			t.Errorf("%s: html without a content type: %v", api, r.err)
		}
		// A body that merely starts like a field name is not a stream.
		r = runSSE(t, api, "", "database unavailable")
		if r.err == nil || !strings.Contains(r.err.Error(), "database unavailable") {
			t.Errorf("%s: plain text without a content type: %v", api, r.err)
		}
	}
}

// TestReplyAndStreamAgreeOnDuplicateNames: the same bytes behave the same
// whether they arrive as a reply or as a stream event.
func TestReplyAndStreamAgreeOnDuplicateNames(t *testing.T) {
	for _, api := range apis {
		dup := strings.Replace(replyBody[api], "{", `{"zz":1,"zz":2,`, 1)
		reply := run(t, api, "application/json", dup)
		if !reply.finished() {
			t.Errorf("%s: reply with duplicate names rejected: %v", api, reply.err)
		}
		if api == "converse" {
			continue
		}
		// The stream's first event carries the same duplicate.
		ev := strings.Replace(streamBody(api), "{", `{"zz":1,"zz":2,`, 1)
		if s := runSSE(t, api, "text/event-stream", ev); !s.finished() {
			t.Errorf("%s: stream event with duplicate names rejected: %v", api, s.err)
		}
	}
}

// TestResponsesDoneWithTrailingSpace: [DONE] padded with whitespace is
// still [DONE], as chatcompletions treats it.
func TestResponsesDoneWithTrailingSpace(t *testing.T) {
	for _, done := range []string{"[DONE]", "[DONE] ", " [DONE]\t", "[DONE]\r"} {
		body := strings.Replace(streamBody("responses"), "data: {\"type\":\"response.completed\"", "data: "+done+"\n\ndata: {\"type\":\"response.completed\"", 1)
		if r := runSSE(t, "responses", "text/event-stream", body); !r.finished() {
			t.Errorf("%q: %v", done, r.err)
		}
	}
}

// TestConverseErrorReplyReachesAdapter: an error body served with a 200
// goes through Adapter.Error as a failing status would, so the Bedrock
// adapter classifies it by exception name.
func TestConverseErrorReplyReachesAdapter(t *testing.T) {
	srv := serve(t, "text/plain", errorBodies["converse"].body)
	c := model("converse", srv.URL, nil).(*converse.Client)
	var seen *transport.StatusError
	c.Adapter.Error = func(se *transport.StatusError) error {
		seen = se
		return &fantasy.Error{Kind: fantasy.ErrAuth, API: converse.API, Message: "hooked"}
	}
	r := runModel(c)
	if fantasy.KindOf(r.err) != fantasy.ErrAuth || seen == nil || !strings.Contains(string(seen.Body), "AccessDeniedException") {
		t.Errorf("kind %v, hook saw %+v: %v", fantasy.KindOf(r.err), seen, r.err)
	}
}
