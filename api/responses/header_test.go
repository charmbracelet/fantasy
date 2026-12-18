package responses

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

// TestAcceptPrecedence: Accept defaults to text/event-stream, and a
// caller's Accept, client-wide or per request, wins as other headers do.
func TestAcceptPrecedence(t *testing.T) {
	stop := errors.New("stop")
	for _, tc := range []struct {
		client, req http.Header
		want        string
	}{
		{nil, nil, "text/event-stream"},
		{http.Header{"accept": {"client"}}, nil, "client"},
		{http.Header{"Accept": {"client"}}, http.Header{"accept": {"request"}}, "request"},
	} {
		c := &Client{Transport: transport.Client{Header: tc.client}}
		var got []string
		c.Adapter.Prepare = func(_ context.Context, c *Call) error {
			got = c.Header.Values("Accept")
			return stop
		}
		req := &fantasy.Request{Model: "m", Header: tc.req, Messages: []fantasy.Message{fantasy.User("hi")}}
		for range c.Stream(context.Background(), req) {
		}
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("client %v, request %v: Accept = %q, want %q", tc.client, tc.req, got, tc.want)
		}
	}
}
