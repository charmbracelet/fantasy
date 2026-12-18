package converse

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
)

// TestPrepareSource: Prepare sees the caller's own request.
func TestPrepareSource(t *testing.T) {
	stop := errors.New("stop")
	req := &fantasy.Request{Model: "us.anthropic.claude-sonnet-4", Messages: []fantasy.Message{fantasy.User("hi")}}
	var got *fantasy.Request
	c := &Client{}
	c.Adapter.Prepare = func(_ context.Context, src *fantasy.Request, w *Request, _ http.Header) (string, error) {
		got = src
		return "", stop
	}
	for _, err := range c.Stream(t.Context(), req) {
		if !errors.Is(err, stop) {
			t.Fatalf("err %v, want the Prepare error", err)
		}
	}
	if got != req {
		t.Fatalf("Prepare got %p, want the caller's request %p", got, req)
	}
}
