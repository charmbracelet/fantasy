package messages

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// TestHeaderNotShared: concurrent Streams whose Prepare adds to a header
// the client already sets must not write into the client's backing array
// (go test -race catches the write; the check below catches it without).
func TestHeaderNotShared(t *testing.T) {
	stop := errors.New("stop")
	vals := make([]string, 1, 4) // spare capacity, as Header.Add leaves
	vals[0] = "client"
	c := &Client{Transport: transport.Client{Header: http.Header{"x-shared": vals}}}
	c.Adapter.Prepare = func(_ context.Context, c *Call) error {
		c.Header.Add("X-Shared", "prepare")
		if got := c.Header.Values("X-Shared"); len(got) != 2 || got[0] != "client" {
			t.Errorf("Call.Header X-Shared = %q, want client then prepare", got)
		}
		return stop
	}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for _, err := range c.Stream(context.Background(), req) {
				if !errors.Is(err, stop) {
					t.Errorf("err %v, want the Prepare error", err)
				}
			}
		})
	}
	wg.Wait()
	if spare := vals[:2][1]; spare != "" {
		t.Fatalf("Prepare wrote %q into the client's header array", spare)
	}
}

// TestBetasNotShared: Options.Betas is added after Transport.Header's
// Anthropic-Beta, which must not append into the client's array.
func TestBetasNotShared(t *testing.T) {
	stop := errors.New("stop")
	vals := make([]string, 1, 4)
	vals[0] = "client-beta"
	c := &Client{Transport: transport.Client{Header: http.Header{"Anthropic-Beta": vals}}, Options: Options{Betas: []string{"a", "b"}}}
	var got []string
	c.Adapter.Prepare = func(_ context.Context, c *Call) error {
		got = c.Header.Values("Anthropic-Beta")
		return stop
	}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
	for range c.Stream(context.Background(), req) {
	}
	if len(got) != 2 || got[0] != "client-beta" || got[1] != "a,b" {
		t.Errorf("Anthropic-Beta = %q, want client-beta then a,b", got)
	}
	if spare := vals[:2][1]; spare != "" {
		t.Fatalf("Options.Betas wrote %q into the client's header array", spare)
	}
}
