package chatcompletions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

func TestEncodeErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		kind   fantasy.ErrorKind
		status int
		typ    string
		msg    string // the message the wire carries; "" keeps the provider's
	}{
		{fantasy.ErrUnknown, 500, "server_error", "upstream request failed"},
		{fantasy.ErrAuth, 401, "authentication_error", "authentication error"},
		{fantasy.ErrRateLimit, 429, "rate_limit_exceeded", "rate limit exceeded"},
		{fantasy.ErrQuota, 429, "insufficient_quota", "insufficient quota"},
		{fantasy.ErrOverloaded, 503, "overloaded_error", "overloaded error"},
		{fantasy.ErrTransient, 500, "server_error", "upstream request failed"},
		{fantasy.ErrContextOverflow, 400, "context_length_exceeded", ""},
		{fantasy.ErrInvalidRequest, 400, "invalid_request_error", ""},
		{fantasy.ErrNotFound, 404, "not_found_error", "not found error"},
		{fantasy.ErrContentFilter, 400, "content_filter", ""},
		{fantasy.ErrReasoningRejected, 400, "reasoning_rejected", ""},
		{fantasy.ErrCanceled, 499, "canceled", "canceled"},
	} {
		t.Run(tc.kind.String(), func(t *testing.T) {
			err := fmt.Errorf("gateway: %w", &fantasy.Error{Kind: tc.kind, Message: "bad \"thing\"", Param: "model"})
			status, _, body := EncodeError(err)
			if status != tc.status {
				t.Fatalf("EncodeError = status %d", status)
			}
			want, param := tc.msg, "" // a redacted kind loses its param too
			if want == "" {
				want, param = `bad "thing"`, "model"
			}
			wire, ok := parseErrorBody(body)
			if !ok || wire.Message != want || wire.Param != param || wire.Type != tc.typ {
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
	status, _, body := EncodeError(&fantasy.Error{Kind: fantasy.ErrInvalidRequest, Code: "custom", Message: "bad"})
	if status != 400 {
		t.Fatal(status)
	}
	wire, _ := parseErrorBody(body)
	if wire.Code != "custom" || wire.Type != "invalid_request_error" {
		t.Fatalf("%+v", wire)
	}
	status, _, body = EncodeError(errors.New("plain"))
	if status != 500 {
		t.Fatal(status)
	}
	wire, _ = parseErrorBody(body)
	if wire.Message != "upstream request failed" || wire.Type != "server_error" {
		t.Fatalf("%+v", wire)
	}
}

func TestEncodeErrorRedactsInternalErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		typ    string
		msg    string
	}{
		{"dial", errors.New("dial tcp 10.1.2.3:443: connection refused"), 500, "server_error", "upstream request failed"},
		{"credentials", errors.New("Post https://user:secret@example.test/v1: timeout"), 500, "server_error", "upstream request failed"},
		{"cause", &fantasy.Error{Kind: fantasy.ErrTransient, Cause: errors.New("dial tcp 10.1.2.3:443")}, 500, "server_error", "upstream request failed"},
		{"provider", &fantasy.Error{Kind: fantasy.ErrUnknown, Message: "upstream provider said no"}, 500, "server_error", "upstream request failed"},
		{"auth", &fantasy.Error{Kind: fantasy.ErrAuth, Message: "The security token included in the request is invalid (AKIAIOSFODNN7EXAMPLE)"}, 401, "authentication_error", "authentication error"},
		{"quota", &fantasy.Error{Kind: fantasy.ErrQuota, Message: "You exceeded your current quota, org-secret-123"}, 429, "insufficient_quota", "insufficient quota"},
		{"overloaded", &fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "arn:aws:bedrock:us-east-1:123456789012:model secret overloaded"}, 503, "overloaded_error", "overloaded error"},
		{"transient", &fantasy.Error{Kind: fantasy.ErrTransient, Message: "<html>proxy secret</html>"}, 500, "server_error", "upstream request failed"},
		{"deadline", context.DeadlineExceeded, 504, "server_error", "upstream request failed"},
		{"wrapped-deadline", fmt.Errorf("read: %w", context.DeadlineExceeded), 504, "server_error", "upstream request failed"},
		{"canceled", context.Canceled, 499, "canceled", "canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := EncodeError(tc.err)
			if status != tc.status {
				t.Fatalf("EncodeError = status %d", status)
			}
			wire, ok := parseErrorBody(body)
			if !ok || wire.Message != tc.msg || wire.Type != tc.typ {
				t.Fatalf("body %s parsed as %+v, %v", body, wire, ok)
			}
			if strings.Contains(string(body), "secret") || strings.Contains(string(body), "AKIA") || strings.Contains(string(body), "arn:aws") {
				t.Fatalf("internal error text reached the client: %s", body)
			}
		})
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
	e := NewStreamEncoder(w, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}}); err != nil {
		t.Fatal(err)
	}
	if w.flushes != 1 {
		t.Fatalf("Start flushed %d times, want 1", w.flushes)
	}
	sendAll(t, e, openPart(0, fantasy.PartText), fantasy.Event{Kind: fantasy.EventTextDelta, Delta: "x"}, textEnd(0, "x"))
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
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
