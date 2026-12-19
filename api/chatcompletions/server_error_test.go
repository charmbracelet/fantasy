package chatcompletions

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"charm.land/fantasy/v2"
)

func TestEncodeErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		kind   fantasy.ErrorKind
		status int
		typ    string
	}{
		{fantasy.ErrUnknown, 500, "server_error"},
		{fantasy.ErrAuth, 401, "authentication_error"},
		{fantasy.ErrRateLimit, 429, "rate_limit_exceeded"},
		{fantasy.ErrQuota, 429, "insufficient_quota"},
		{fantasy.ErrOverloaded, 503, "overloaded_error"},
		{fantasy.ErrTransient, 500, "server_error"},
		{fantasy.ErrContextOverflow, 400, "context_length_exceeded"},
		{fantasy.ErrInvalidRequest, 400, "invalid_request_error"},
		{fantasy.ErrNotFound, 404, "not_found_error"},
		{fantasy.ErrContentFilter, 400, "content_filter"},
		{fantasy.ErrReasoningRejected, 400, "reasoning_rejected"},
		{fantasy.ErrCanceled, 499, "canceled"},
	} {
		t.Run(tc.kind.String(), func(t *testing.T) {
			err := fmt.Errorf("gateway: %w", &fantasy.Error{Kind: tc.kind, Message: "bad \"thing\"", Param: "model"})
			body, status, encErr := EncodeError(err)
			if encErr != nil || status != tc.status {
				t.Fatalf("EncodeError = status %d, error %v", status, encErr)
			}
			wire, ok := parseErrorBody(body)
			if !ok || wire.Message != `bad "thing"` || wire.Param != "model" || wire.Type != tc.typ {
				t.Fatalf("body %s parsed as %+v, %v", body, wire, ok)
			}
			classified := chunkError(&wire, body)
			// ErrInvalidRequest is exempt: the client deliberately leaves the
			// "invalid_request_error" type unmapped so an out-of-credit
			// message under it still classifies as quota (see
			// TestClientHTTPErrors); a 400 status already maps to it.
			if fantasy.KindOf(classified) != tc.kind && tc.kind != fantasy.ErrUnknown && tc.kind != fantasy.ErrInvalidRequest && tc.kind != fantasy.ErrReasoningRejected && tc.kind != fantasy.ErrCanceled {
				t.Errorf("classified as %v, want %v", fantasy.KindOf(classified), tc.kind)
			}
		})
	}
}

func TestEncodeErrorPreservesCodeAndPlainError(t *testing.T) {
	body, status, err := EncodeError(&fantasy.Error{Kind: fantasy.ErrInvalidRequest, Code: "custom", Message: "bad"})
	if err != nil || status != 400 {
		t.Fatal(status, err)
	}
	wire, _ := parseErrorBody(body)
	if wire.Code != "custom" || wire.Type != "invalid_request_error" {
		t.Fatalf("%+v", wire)
	}
	body, status, err = EncodeError(errors.New("plain"))
	if err != nil || status != 500 {
		t.Fatal(status, err)
	}
	wire, _ = parseErrorBody(body)
	if wire.Message != "plain" || wire.Type != "server_error" {
		t.Fatalf("%+v", wire)
	}
}

type serverFlushWriter struct {
	bytes.Buffer
	flushes int
	err     error
}

func (w *serverFlushWriter) Flush() error {
	w.flushes++
	return w.err
}

func TestServerStreamFlushesErrorWriter(t *testing.T) {
	w := new(serverFlushWriter)
	e := NewStreamEncoder(w, StreamOptions{})
	if err := e.Start(fantasy.ResponseInfo{}); err != nil {
		t.Fatal(err)
	}
	if w.flushes != 1 {
		t.Fatalf("Start flushed %d times, want 1", w.flushes)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Finish(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	// Finish writes the finish chunk and [DONE], one flush per SSE event.
	if w.flushes != 4 {
		t.Fatalf("four events flushed %d times", w.flushes)
	}
	if err := e.Flush(); err != nil {
		t.Fatal(err)
	}
	if w.flushes != 5 {
		t.Fatalf("explicit Flush did not reach writer: %d", w.flushes)
	}
}
