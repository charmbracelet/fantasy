package generatecontent

import (
	"encoding/json/jsontext"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// TestServerStreamInvalidEvents checks that an event breaking the stream
// contract is an error that ends the stream: a part ended twice (which
// wrote a tool call twice), Start twice, a part started twice, and a
// delta after its part ended or before it started. The failure is sticky:
// what follows, Finish included, returns an error and writes nothing, so
// one tool call is on the wire once.
func TestServerStreamInvalidEvents(t *testing.T) {
	call := fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f", Input: jsonValue(`{}`)}}
	text := fantasy.Part{Kind: fantasy.PartText}
	full := fantasy.Part{Kind: fantasy.PartText, Text: "x"}
	for name, tc := range map[string]struct {
		events []fantasy.Event
		at     int    // the event that is invalid
		wire   string // what must not be on the wire
	}{
		"part ended twice":    {[]fantasy.Event{startEvent("m"), psEvent(0, call), pendEvent(0, call), pendEvent(0, call), finEvent()}, 3, ""},
		"part started twice":  {[]fantasy.Event{startEvent("m"), psEvent(0, text), psEvent(0, text), finEvent()}, 2, `"text"`},
		"start twice":         {[]fantasy.Event{startEvent("m"), startEvent("m"), finEvent()}, 1, `"text"`},
		"delta after end":     {[]fantasy.Event{startEvent("m"), psEvent(0, text), tdEvent(0, "x"), pendEvent(0, full), tdEvent(0, "y"), finEvent()}, 4, `"y"`},
		"arguments after end": {[]fantasy.Event{startEvent("m"), psEvent(0, call), pendEvent(0, call), tidEvent(0, `{"a":1}`), finEvent()}, 3, `"a":1`},
		"delta before start":  {[]fantasy.Event{startEvent("m"), tdEvent(0, "x"), psEvent(0, text), finEvent()}, 1, `"text"`},
	} {
		for _, alt := range []bool{false, true} {
			t.Run(name+"/"+map[bool]string{false: "array", true: "sse"}[alt], func(t *testing.T) {
				var out strings.Builder
				e := NewStreamEncoder(&out, EncodeOptions{JSONArray: !alt})
				errs := make([]error, len(tc.events))
				for i, ev := range tc.events {
					errs[i] = e.Event(ev)
				}
				if errs[tc.at] == nil {
					t.Fatalf("the invalid event was accepted:\n%s", out.String())
				}
				fe, ok := errs[tc.at].(*fantasy.Error)
				if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != "events" {
					t.Fatalf("invalid event error %v, want ErrInvalidRequest at \"events\"", errs[tc.at])
				}
				wire := out.String()
				for i := tc.at + 1; i < len(tc.events); i++ {
					if errs[i] == nil {
						t.Errorf("event %d after the invalid one returned nil", i)
					}
				}
				if out.String() != wire {
					t.Errorf("something was written after the invalid event:\n%s", out.String())
				}
				if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish}); err == nil {
					t.Error("Finish after an invalid event returned nil")
				}
				if out.String() != wire {
					t.Errorf("Finish wrote after an invalid event:\n%s", out.String())
				}
				if tc.wire != "" && strings.Contains(wire, tc.wire) {
					t.Errorf("the wire carries %s after the invalid event:\n%s", tc.wire, wire)
				}
				// Fail still ends the broken stream, once.
				if err := e.Fail(errs[tc.at]); err != nil {
					t.Fatalf("Fail after an invalid event: %v", err)
				}
				full := out.String()
				if !strings.Contains(full[len(wire):], `"error"`) || !alt && !jsontext.Value(full).IsValid() {
					t.Errorf("Fail after an invalid event wrote:\n%s", full)
				}
				if e.Fail(errs[tc.at]) == nil || e.Event(finEvent()) == nil || out.String() != full {
					t.Errorf("the stream did not end with Fail:\n%s", out.String())
				}
			})
		}
	}
	// One tool call is one functionCall on the wire, both framings.
	for _, alt := range []bool{false, true} {
		wire, got := encodeEvents(t, []fantasy.Event{startEvent("m"), psEvent(0, call), pendEvent(0, call), finEvent()}, EncodeOptions{JSONArray: !alt})
		if n := strings.Count(wire, "functionCall"); n != 1 || len(gather(t, got).Message.ToolCalls()) != 1 {
			t.Errorf("alt=%v: %d functionCall on the wire\n%s", alt, n, wire)
		}
	}
}

func psEvent(i int, p fantasy.Part) fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventPartStart, Index: i, Part: &p}
}

func pendEvent(i int, p fantasy.Part) fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: &p}
}

func tdEvent(i int, s string) fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventTextDelta, Index: i, Delta: s}
}

func tidEvent(i int, s string) fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: i, Delta: s}
}

func finEvent() fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}
}

// TestServerStreamFailKinds checks that an error that fails a stream
// after some output keeps its kind and its RetryAfter through the client,
// which reads both framings' error chunk: a canceled call is not retryable.
func TestServerStreamFailKinds(t *testing.T) {
	for _, alt := range []bool{false, true} {
		for name, tc := range map[string]struct {
			kind    fantasy.ErrorKind
			noRetry bool   // the client must not retry the request
			msg     string // what the wire carries: the provider's or the generic text
		}{
			"rate limit": {fantasy.ErrRateLimit, false, "the rate limit for this model was exceeded; retry later"},
			"quota":      {fantasy.ErrQuota, true, "the quota for this model was exceeded"},
			"canceled":   {fantasy.ErrCanceled, true, "request cancelled by the client"},
			"overloaded": {fantasy.ErrOverloaded, false, "the model is overloaded. Please try again later."},
		} {
			t.Run(name+"/"+map[bool]string{false: "array", true: "sse"}[alt], func(t *testing.T) {
				var out strings.Builder
				e := NewStreamEncoder(&out, EncodeOptions{JSONArray: !alt})
				e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}})
				e.Event(psEvent(0, fantasy.Part{Kind: fantasy.PartText}))
				e.Event(tdEvent(0, "partial"))
				if err := e.Fail(&fantasy.Error{Kind: tc.kind, Message: "busy", RetryAfter: 3 * time.Second}); err != nil {
					t.Fatal(err)
				}
				err := modelError(t, serverClient(t, out.String(), alt))
				fe, ok := err.(*fantasy.Error)
				if !ok || fe.Kind != tc.kind || fe.RetryAfter != 3*time.Second || fe.Message != tc.msg || fe.Retryable() == tc.noRetry {
					t.Fatalf("alt=%v: client read %v %+v\n%s", alt, err, fe, out.String())
				}
			})
		}
	}
}

// TestServerStreamKeepaliveBeforeStart: a keepalive before Start writes
// nothing in SSE mode, so a gateway can still fail over before its first
// chunk; once Start has been called it is written as an SSE comment.
func TestServerStreamKeepaliveBeforeStart(t *testing.T) {
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("keepalive before Start wrote:\n%s", out.String())
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "r1", Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), ": keepalive") {
		t.Fatalf("keepalive after Start not written:\n%s", out.String())
	}
}

type plainFlusher struct {
	strings.Builder
	flushes int
}

func (w *plainFlusher) Flush() { w.flushes++ }

type errFlusher struct {
	strings.Builder
	flushes int
	err     error
}

func (w *errFlusher) Flush() error { w.flushes++; return w.err }

// unwrapper hides its writer's Flush behind Unwrap, as a middleware that
// tracks the status code does.
type unwrapper struct{ w io.Writer }

func (u unwrapper) Write(b []byte) (int, error) { return u.w.Write(b) }
func (u unwrapper) Unwrap() io.Writer           { return u.w }

// TestServerStreamFlushesChunks: each chunk is flushed once as it is
// written, whichever way the writer flushes and in both framings; a stream
// that is not flushed reaches the client in one piece at its end.
func TestServerStreamFlushesChunks(t *testing.T) {
	for _, alt := range []bool{false, true} {
		plain, failing, inner := new(plainFlusher), new(errFlusher), new(plainFlusher)
		for name, tc := range map[string]struct {
			w       io.Writer
			flushes *int
		}{
			"Flush()":       {plain, &plain.flushes},
			"Flush() error": {failing, &failing.flushes},
			"Unwrap()":      {unwrapper{inner}, &inner.flushes},
		} {
			e := NewStreamEncoder(tc.w, EncodeOptions{JSONArray: !alt})
			e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}})
			e.Event(psEvent(0, fantasy.Part{Kind: fantasy.PartText}))
			for i := 1; i <= 3; i++ {
				if err := e.Event(tdEvent(0, "x")); err != nil {
					t.Fatal(err)
				}
				if *tc.flushes != i {
					t.Errorf("alt=%v %s: %d flushes after %d chunks", alt, name, *tc.flushes, i)
				}
			}
		}
		// A flush that fails is a write that failed.
		w := &errFlusher{err: io.ErrClosedPipe}
		e := NewStreamEncoder(w, EncodeOptions{JSONArray: !alt})
		e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}})
		e.Event(psEvent(0, fantasy.Part{Kind: fantasy.PartText}))
		if err := e.Event(tdEvent(0, "x")); !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("alt=%v: failed flush gave %v", alt, err)
		}
		if err := e.Event(tdEvent(0, "y")); err == nil {
			t.Errorf("alt=%v: the stream stayed open after a failed flush", alt)
		}
	}
}

// TestServerStreamExplicitFlushSticky: a failed Flush ends the stream as a
// failed write does.
func TestServerStreamExplicitFlushSticky(t *testing.T) {
	w := new(errFlusher)
	e := NewStreamEncoder(w, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Flush(); err != nil {
		t.Fatal(err)
	}
	w.err = io.ErrClosedPipe
	if err := e.Flush(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Flush = %v", err)
	}
	w.err = nil
	n := w.Len()
	if err := e.Event(psEvent(0, fantasy.Part{Kind: fantasy.PartText})); err == nil {
		t.Error("Event after a failed Flush succeeded")
	}
	if err := e.Fail(errors.New("x")); err == nil {
		t.Error("Fail after a failed Flush succeeded")
	}
	if w.Len() != n {
		t.Errorf("wrote after a failed Flush: %q", w.String()[n:])
	}
}

// TestServerStreamUnencodablePartSticky: a part that cannot be written is
// missing from the reply, so the reply cannot finish.
func TestServerStreamUnencodablePartSticky(t *testing.T) {
	nameless := fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Input: jsonValue(`{}`)}}
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{})
	for _, ev := range []fantasy.Event{startEvent("m"), psEvent(0, nameless)} {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	broken := e.Event(pendEvent(0, nameless))
	if fantasy.KindOf(broken) != fantasy.ErrInvalidRequest {
		t.Fatalf("a call without a name: %v", broken)
	}
	if err := e.Event(finEvent()); err != broken || out.Len() != 0 {
		t.Errorf("finish: %v, wrote %s", err, out.String())
	}
	if err := e.Fail(broken); err != nil || !strings.Contains(out.String(), `"error"`) {
		t.Errorf("Fail: %v, wrote %s", err, out.String())
	}
}

// TestStreamEmptyData: a data line with nothing in it is no chunk.
func TestStreamEmptyData(t *testing.T) {
	const chunk = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}]}`
	r, err := generate(t, client(t, &server{ctype: "text/event-stream", body: sseBody("", chunk, " ")}), &fantasy.Request{Model: "m"})
	if err != nil || r.Text() != "hi" {
		t.Errorf("%+v, %v", r, err)
	}
}
