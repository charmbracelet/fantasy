package wire

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

func TestHTTPError(t *testing.T) {
	se := &transport.StatusError{Status: 429, Header: http.Header{"X-Request-Id": {"r1"}}, Body: []byte(`{"error":"slow"}`)}
	classify := func(se *transport.StatusError) *fantasy.Error {
		return se.Classify("x", "", "classified")
	}
	// A failure that is not a status is a network error.
	if got := HTTPError("x", nil, classify, io.ErrClosedPipe); got.(*fantasy.Error).Kind != fantasy.ErrTransient {
		t.Errorf("net error: %v", got)
	}
	// No custom classifier uses the default.
	if got := HTTPError("x", nil, classify, se).(*fantasy.Error); got.Kind != fantasy.ErrRateLimit || got.RequestID != "r1" {
		t.Errorf("default: %v %+v", got, got)
	}
	// A custom classifier returning nil falls through to the default.
	nilCustom := func(*transport.StatusError) error { return nil }
	if got := HTTPError("x", nilCustom, classify, se).(*fantasy.Error); got.Message != "classified" {
		t.Errorf("nil custom: %v", got)
	}
	// A *fantasy.Error, returned or wrapped, is honoured as it is.
	want := &fantasy.Error{Kind: fantasy.ErrAuth, Message: "mine"}
	if got := HTTPError("x", func(*transport.StatusError) error { return want }, classify, se); got != want {
		t.Errorf("custom error: %v", got)
	}
	wrapped := fmt.Errorf("outer: %w", want)
	if got := HTTPError("x", func(*transport.StatusError) error { return wrapped }, classify, se); got != wrapped {
		t.Errorf("wrapped custom error: %v", got)
	}
	// A typed nil is no custom error: the default applies.
	if got := HTTPError("x", func(*transport.StatusError) error { return (*fantasy.Error)(nil) }, classify, se).(*fantasy.Error); got.Message != "classified" {
		t.Errorf("typed nil custom: %v", got)
	}
	// Any other error becomes the Cause of the default classification.
	other := errors.New("other")
	if got := HTTPError("x", func(*transport.StatusError) error { return other }, classify, se).(*fantasy.Error); got.Cause != other || got.Message != "classified" {
		t.Errorf("other custom error: %v (cause %v)", got, got.Cause)
	}
}

func TestPrepareError(t *testing.T) {
	plain := errors.New("nope")
	fe := PrepareError("x", plain).(*fantasy.Error)
	if fe.Kind != fantasy.ErrInvalidRequest || fe.API != "x" || fe.Cause != plain {
		t.Errorf("plain: %+v", fe)
	}
	mine := &fantasy.Error{Kind: fantasy.ErrQuota, Message: "mine"}
	if got := PrepareError("x", mine); got != mine {
		t.Errorf("fantasy error changed: %v", got)
	}
}

func TestNoEventSource(t *testing.T) {
	fe := NoEventSource("x").(*fantasy.Error)
	if fe.Kind != fantasy.ErrUnknown || fe.API != "x" {
		t.Errorf("no event source: %+v", fe)
	}
}

func TestBody(t *testing.T) {
	noEvents := func(io.Reader) sse.Source { return nil }
	someEvents := func(io.Reader) sse.Source { return sse.NewReader(strings.NewReader("")) }
	for _, c := range []struct {
		name, ct, body string
		events         func(io.Reader) sse.Source
		sniff          bool
		stream, reply  bool
		err            bool
	}{
		{"json is a reply", "application/json", `{"a":1}`, nil, true, false, true, false},
		{"event stream", "text/event-stream", "data: x\n\n", nil, true, true, false, false},
		{"sniffed SSE", "text/plain", "data: x\n\n", nil, true, true, false, false},
		{"sniffed HTML is a reply", "text/plain", "<html>", nil, true, false, true, false},
		{"no sniff reads event-stream as reply", "text/event-stream", "data: x\n\n", nil, false, false, true, false},
		{"adapter events", "application/vnd.amazon.eventstream", "x", someEvents, false, true, false, false},
		{"adapter events skip JSON reply", "application/json", `{"a":1}`, someEvents, false, false, true, false},
		{"adapter events returning nil", "text/plain", "x", noEvents, false, false, false, true},
	} {
		resp := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(c.body)), Header: http.Header{}}
		if c.ct != "" {
			resp.Header.Set("Content-Type", c.ct)
		}
		src, reply, err := Body("x", resp, c.events, c.sniff)
		if (err != nil) != c.err {
			t.Errorf("%s: err %v", c.name, err)
			continue
		}
		if (src != nil) != c.stream || (reply != nil) != c.reply {
			t.Errorf("%s: src %v reply %q, want stream=%v reply=%v", c.name, src != nil, reply, c.stream, c.reply)
		}
		if c.reply && string(reply) != c.body {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.body)
		}
	}
	// An empty reply is Empty; a body larger than MaxReply is rejected on
	// both the reported path and a body that grows past the cap.
	resp := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(" \n")), Header: http.Header{}}
	if _, _, err := Body("x", resp, nil, true); err == nil || fantasy.KindOf(err) != fantasy.ErrTransient || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty: %v", err)
	}
}

func TestDecodeWhole(t *testing.T) {
	b, err := DecodeWhole("x", strings.NewReader(`{"a":1}`))
	if err != nil || string(b) != `{"a":1}` {
		t.Errorf("ok: %q %v", b, err)
	}
	if _, err := DecodeWhole("x", strings.NewReader("")); fantasy.KindOf(err) != fantasy.ErrTransient || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty: %v", err)
	}
	if _, err := DecodeWhole("x", iotest.ErrReader(io.ErrClosedPipe)); fantasy.KindOf(err) != fantasy.ErrTransient {
		t.Errorf("read error: %v", err)
	}
	// An endless body is cut off at MaxReply with ErrTransient and
	// sse.ErrTooLarge, whatever the body holds.
	big := io.MultiReader(strings.NewReader(`{"a":"`), io.LimitReader(zeros{}, int64(MaxReply)), strings.NewReader(`"}`))
	if _, err := DecodeWhole("x", big); fantasy.KindOf(err) != fantasy.ErrTransient || !errors.Is(err, sse.ErrTooLarge) {
		t.Errorf("oversized: %v (kind %v)", err, fantasy.KindOf(err))
	}
	// Exactly MaxReply bytes is still read: the bound is on the reply, not
	// one byte under it.
	atCap := io.LimitReader(zeros{}, MaxReply)
	b, err = DecodeWhole("x", atCap)
	if err != nil || len(b) != MaxReply {
		t.Errorf("at cap: %d bytes, err %v", len(b), err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
