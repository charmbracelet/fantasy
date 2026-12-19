package bedrock

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/transport"
)

// The review's regressions for the Converse server-direction codec, read
// back through this adapter's eventstream writer and reader: error kinds
// survive the wire, labelled events are not guessed from their payload, and
// interleaved split runes complete per part.

// srvClient answers every request with body and the given status and
// content type, as a Bedrock endpoint would.
func srvClient(status int, ctype string, body []byte) *converse.Client {
	c := NewConverse("us-east-1", transport.Bearer("k"))
	c.Transport.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {ctype}, "X-Amzn-Requestid": {"rid"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}
	return c
}

// srvRead streams one request, returning the events and the error that
// ended the stream, if any.
func srvRead(t *testing.T, c *converse.Client) ([]fantasy.Event, error) {
	t.Helper()
	var out []fantasy.Event
	var got error
	for ev, err := range c.Stream(t.Context(), &fantasy.Request{Model: "m", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if err != nil {
			got = err
			break
		}
		out = append(out, ev)
	}
	return out, got
}

// srvEncode runs fantasy events through a fresh stream encoder.
func srvEncode(t *testing.T, events []fantasy.Event) []converse.StreamEvent {
	t.Helper()
	e := converse.NewStreamEncoder(converse.StreamOptions{})
	var out []converse.StreamEvent
	for _, ev := range events {
		var ps []converse.StreamEvent
		var err error
		switch ev.Kind {
		case fantasy.EventStart:
			var se converse.StreamEvent
			se, err = e.Start(*ev.Info)
			if se.Payload != nil {
				ps = []converse.StreamEvent{se}
			}
		case fantasy.EventFinish:
			ps, err = e.Finish(ev)
		default:
			ps, err = e.Event(ev)
		}
		if err != nil {
			t.Fatalf("encoding %v: %v", ev.Kind, err)
		}
		out = append(out, ps...)
	}
	return out
}

// srvFrame writes labelled events as eventstream frames with the writer a
// gateway uses, each under its own :event-type.
func srvFrame(t *testing.T, events []converse.StreamEvent) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := NewEventStreamWriter(&buf)
	for _, e := range events {
		if err := w.Write(e.Type, e.Payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func srvGather(t *testing.T, events []fantasy.Event) *fantasy.Response {
	t.Helper()
	var a fantasy.Accumulator
	for _, ev := range events {
		a.Add(ev)
	}
	if !a.Finished() {
		t.Fatalf("no finish in %d events", len(events))
	}
	return a.Response()
}

func srvStart() fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}
}

func srvTextPart(i int, text string) []fantasy.Event {
	return []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: i, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: i, Delta: text},
		{Kind: fantasy.EventPartEnd, Index: i, Part: &fantasy.Part{Kind: fantasy.PartText, Text: text}},
	}
}

// TestConverseServerErrorRoundTrip: EncodeError's body and status read back
// through the Bedrock classifier as the kind that went in. Cancellation is
// not retryable. Two losses are pinned: ErrUnknown and a deadline read back
// as ErrTransient, which a client may retry (the envelope has no name for a
// failure of no known kind, and a deadline is the upstream request timing
// out, not the caller canceling).
func TestConverseServerErrorRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		kind  fantasy.ErrorKind
		want  fantasy.ErrorKind
		retry bool
	}{
		{fantasy.ErrAuth, fantasy.ErrAuth, false},
		{fantasy.ErrRateLimit, fantasy.ErrRateLimit, true},
		{fantasy.ErrQuota, fantasy.ErrQuota, false},
		{fantasy.ErrOverloaded, fantasy.ErrOverloaded, true},
		{fantasy.ErrTransient, fantasy.ErrTransient, true},
		{fantasy.ErrInvalidRequest, fantasy.ErrInvalidRequest, false},
		{fantasy.ErrNotFound, fantasy.ErrNotFound, false},
		{fantasy.ErrCanceled, fantasy.ErrCanceled, false},
		{fantasy.ErrUnknown, fantasy.ErrTransient, true}, // pinned loss
	} {
		t.Run(tc.kind.String(), func(t *testing.T) {
			body, status, err := converse.EncodeError(fmt.Errorf("wrap: %w", &fantasy.Error{Kind: tc.kind, Message: "gateway says no"}))
			if err != nil {
				t.Fatal(err)
			}
			_, got := srvRead(t, srvClient(status, "application/json", body))
			fe, ok := got.(*fantasy.Error)
			if !ok {
				t.Fatalf("client accepted the error body %s (status %d): %v", body, status, got)
			}
			if fe.Kind != tc.want || fe.Retryable() != tc.retry {
				t.Errorf("%s -> %d %s => kind=%v retryable=%v, want %v retryable=%v", tc.kind, status, body, fe.Kind, fe.Retryable(), tc.want, tc.retry)
			}
		})
	}
	// context.Canceled and context.DeadlineExceeded themselves.
	for _, tc := range []struct {
		src   error
		want  fantasy.ErrorKind
		retry bool
	}{
		{context.Canceled, fantasy.ErrCanceled, false},
		{context.DeadlineExceeded, fantasy.ErrTransient, true}, // pinned loss: a timeout, not a cancel
	} {
		body, status, err := converse.EncodeError(tc.src)
		if err != nil {
			t.Fatal(err)
		}
		_, got := srvRead(t, srvClient(status, "application/json", body))
		fe, ok := got.(*fantasy.Error)
		if !ok || fe.Kind != tc.want || fe.Retryable() != tc.retry {
			t.Errorf("%v -> %d %s => %v, want %v retryable=%v", tc.src, status, body, got, tc.want, tc.retry)
		}
	}
}

// TestConverseStreamFailRoundTrip: a Fail event, framed as an exception
// mid-stream, reads back as the kind that went in; canceled is not
// retryable.
func TestConverseStreamFailRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		kind fantasy.ErrorKind
		typ  string // the eventstream :exception-type
	}{
		{fantasy.ErrRateLimit, "throttlingException"},
		{fantasy.ErrCanceled, "operationCanceledException"},
		{fantasy.ErrTransient, "modelStreamErrorException"},
		{fantasy.ErrInvalidRequest, "validationException"},
	} {
		t.Run(tc.kind.String(), func(t *testing.T) {
			e := converse.NewStreamEncoder(converse.StreamOptions{})
			start, err := e.Start(fantasy.ResponseInfo{Model: "m"})
			if err != nil {
				t.Fatal(err)
			}
			se, err := e.Fail(&fantasy.Error{Kind: tc.kind, Message: "boom"})
			if err != nil {
				t.Fatal(err)
			}
			if se.Type != tc.typ {
				t.Errorf("Fail type %q, want %q", se.Type, tc.typ)
			}
			body := append(srvFrame(t, []converse.StreamEvent{start}), exceptionFrame(se.Type, string(se.Payload))...)
			_, got := srvRead(t, srvClient(200, "application/vnd.amazon.eventstream", body))
			fe, ok := got.(*fantasy.Error)
			if !ok || fe.Kind != tc.kind {
				t.Fatalf("in-stream %s came back as %v", tc.kind, got)
			}
			if tc.kind == fantasy.ErrCanceled && fe.Retryable() {
				t.Error("canceled came back retryable in stream")
			}
		})
	}
}

// TestConverseStreamLabelledTextRoundTrip: a text delta whose text is "role"
// or "start" is a contentBlockDelta, not the messageStart or
// contentBlockStart a payload-substring guess would name. Both round-trip
// through the eventstream writer and reader.
func TestConverseStreamLabelledTextRoundTrip(t *testing.T) {
	for _, txt := range []string{"role", "start"} {
		events := append([]fantasy.Event{srvStart()}, srvTextPart(0, txt)...)
		events = append(events, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
		out := srvEncode(t, events)
		for _, se := range out {
			if bytes.Contains(se.Payload, []byte(`"delta"`)) && se.Type != converse.EventContentBlockDelta {
				t.Errorf("text %q: delta labelled %q", txt, se.Type)
			}
		}
		got, err := srvRead(t, srvClient(200, "application/vnd.amazon.eventstream", srvFrame(t, out)))
		if err != nil {
			t.Fatalf("text %q: client error %v", txt, err)
		}
		if text := srvGather(t, got).Text(); text != txt {
			t.Errorf("text %q round trip = %q", txt, text)
		}
	}
	// Both in one stream, as two parts.
	events := append([]fantasy.Event{srvStart()}, srvTextPart(0, "role")...)
	events = append(events, srvTextPart(1, "start")...)
	events = append(events, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	got, err := srvRead(t, srvClient(200, "application/vnd.amazon.eventstream", srvFrame(t, srvEncode(t, events))))
	if err != nil {
		t.Fatal(err)
	}
	parts := srvGather(t, got).Message.Parts
	if len(parts) != 2 || parts[0].Text != "role" || parts[1].Text != "start" {
		t.Errorf("two labelled text parts: %+v", parts)
	}
}

// TestConverseStreamInterleavedSplitRunes: two text parts whose deltas split
// a rune and interleave each complete their own rune (one shared pending
// slot used to lose the first part's held bytes).
func TestConverseStreamInterleavedSplitRunes(t *testing.T) {
	const emoji = "😀"
	events := []fantasy.Event{
		srvStart(),
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "a" + emoji[:2]},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: "b" + emoji[:1]},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: emoji[2:] + "c"},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: emoji[1:] + "d"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "a" + emoji + "c"}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "b" + emoji + "d"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	got, err := srvRead(t, srvClient(200, "application/vnd.amazon.eventstream", srvFrame(t, srvEncode(t, events))))
	if err != nil {
		t.Fatal(err)
	}
	parts := srvGather(t, got).Message.Parts
	if len(parts) != 2 || parts[0].Text != "a"+emoji+"c" || parts[1].Text != "b"+emoji+"d" {
		t.Errorf("interleaved split runes corrupted: %+v", parts)
	}
}

// TestConverseStreamInterleavedToolInputRunes: the same for two parallel
// tool-call inputs split mid-rune and interleaved.
func TestConverseStreamInterleavedToolInputRunes(t *testing.T) {
	const emoji = "😀"
	in0 := `{"a":"` + emoji + `"}`
	in1 := `{"b":"` + emoji + `"}`
	events := []fantasy.Event{
		srvStart(),
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t0", Name: "f"}}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t1", Name: "g"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: `{"a":"` + emoji[:2]},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `{"b":"` + emoji[:1]},
		{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: emoji[2:] + `"}`},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: emoji[1:] + `"}`},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t0", Name: "f", Input: []byte(in0)}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t1", Name: "g", Input: []byte(in1)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	got, err := srvRead(t, srvClient(200, "application/vnd.amazon.eventstream", srvFrame(t, srvEncode(t, events))))
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	calls := srvGather(t, got).Message.ToolCalls()
	if len(calls) != 2 || string(calls[0].Input) != in0 || string(calls[1].Input) != in1 || calls[0].Invalid || calls[1].Invalid {
		t.Errorf("interleaved parallel tool inputs corrupted: %+v", calls)
	}
}
