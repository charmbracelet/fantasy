package converse

import (
	"context"
	"errors"
	"testing"

	"charm.land/fantasy/v2"
)

// TestPrepareSource: Prepare sees the caller's own request.
func TestPrepareSource(t *testing.T) {
	stop := errors.New("stop")
	req := &fantasy.Request{Model: "us.anthropic.claude-sonnet-4", Messages: []fantasy.Message{fantasy.User("hi")}}
	var got *fantasy.Request
	c := &Client{}
	c.Adapter.Prepare = func(_ context.Context, c *Call) error {
		got = c.Src
		return stop
	}
	for _, err := range c.Stream(t.Context(), req) {
		if !errors.Is(err, stop) || fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
			t.Fatalf("err %v, want the Prepare error as ErrInvalidRequest", err)
		}
	}
	if got != req {
		t.Fatalf("Prepare got %p, want the caller's request %p", got, req)
	}
}
