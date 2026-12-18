package chatcompletions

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

// TestRequestOptionsFirst: NewRequest prefers the request's own *Options
// over opts, as Stream does and the other api packages do.
func TestRequestOptionsFirst(t *testing.T) {
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}, Options: []fantasy.Option{&Options{User: "own"}}}
	w, err := NewRequest(req, &Options{User: "default"})
	if err != nil || w.User != "own" {
		t.Fatalf("User %q, err %v; want the request's own", w.User, err)
	}
	req.Options = nil
	if w, _ := NewRequest(req, &Options{User: "default"}); w.User != "default" {
		t.Fatalf("User %q, want opts' without request Options", w.User)
	}
	if w, _ := NewRequest(req, nil); w.User != "" {
		t.Fatalf("User %q with nil opts", w.User)
	}
}

// TestTypedNilOptions: a typed-nil *Options in the request means none,
// not a panic, in NewRequest and Stream alike.
func TestTypedNilOptions(t *testing.T) {
	stop := errors.New("stop")
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}, Options: []fantasy.Option{(*Options)(nil)}}
	if w, err := NewRequest(req, &Options{User: "default"}); err != nil || w.User != "default" {
		t.Fatalf("NewRequest: User %q, err %v; want the default", w.User, err)
	}
	c := &Client{Options: Options{User: "default", ReasoningTags: &Tags{Open: "<think>", Close: "</think>"}}}
	var user string
	c.Adapter.Prepare = func(_ context.Context, c *Call) error {
		user = c.Request.User
		return stop
	}
	for range c.Stream(context.Background(), req) {
	}
	if user != "default" {
		t.Fatalf("Stream: User %q, want the client default", user)
	}
}
