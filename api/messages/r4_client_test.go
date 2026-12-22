package messages

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

type r4Reply struct{ ctype, body string }

func (c r4Reply) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {c.ctype}}, Body: io.NopCloser(strings.NewReader(c.body)), Request: r}, nil
}

// r4Generate answers one request with a 200 of the given type and body.
func r4Generate(t *testing.T, ctype, body string) (*fantasy.Response, error) {
	t.Helper()
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: r4Reply{ctype, body}}}}
	return fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m", MaxTokens: 100, Messages: []fantasy.Message{fantasy.User("hi")}})
}

const r4Stream = `data: {"type":"message_start","message":{"id":"msg_1","model":"m"}}` + "\n\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` + "\n\n" + `data: {"type":"message_stop"}` + "\n\n"

// TestTrailerAfterTerminalEvent: net/http fills Trailer only once the body
// is read to its end, which comes after the event that ends the stream.
func TestTrailerAfterTerminalEvent(t *testing.T) {
	for _, declared := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			name := http.TrailerPrefix + "X-Prism-Dollar-Savings"
			if declared {
				name = "X-Prism-Dollar-Savings"
				w.Header().Set("Trailer", name)
			}
			io.WriteString(w, r4Stream)
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
			w.Header().Set(name, "0.42")
		}))
		c := &Client{Transport: transport.Client{BaseURL: srv.URL, HTTP: srv.Client()}}
		resp, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m", MaxTokens: 100, Messages: []fantasy.Message{fantasy.User("hi")}})
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := resp.Info.Trailer.Get("X-Prism-Dollar-Savings"); got != "0.42" {
			t.Errorf("declared %v: trailer %q, want 0.42", declared, got)
		}
	}
}

// TestLingeringServer: a server that holds the connection open after the
// terminal event must not hold back the finish, and the trailers it promised
// but never sent are not reported.
func TestLingeringServer(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Trailer", "X-Prism-Dollar-Savings")
		io.WriteString(w, r4Stream)
		w.(http.Flusher).Flush()
		<-stop
	}))
	defer srv.Close()
	defer close(stop)
	c := &Client{Transport: transport.Client{BaseURL: srv.URL, HTTP: srv.Client()}}
	done := make(chan error, 1)
	go func() {
		resp, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m", MaxTokens: 100, Messages: []fantasy.Message{fantasy.User("hi")}})
		if err == nil && resp.Info.Trailer != nil {
			t.Errorf("trailer %v", resp.Info.Trailer)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the finish waits for the connection to close")
	}
}
