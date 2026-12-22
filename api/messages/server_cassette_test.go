package messages

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/internal/cassette"
)

// serverCassettes are the recorded Messages interactions: each request body
// and its response.
func serverCassettes(t *testing.T) []struct {
	file         string
	interactions []cassette.Interaction
} {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "*", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	more, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "v2", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out []struct {
		file         string
		interactions []cassette.Interaction
	}
	for _, file := range append(files, more...) {
		is, err := cassette.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, struct {
			file         string
			interactions []cassette.Interaction
		}{file, is})
	}
	return out
}

// TestServerResponseCassettes re-encodes every recorded reply: the v2 client
// reads the recording into events, the server encoder writes those events
// back, and the client reads the result into the same events, checked with
// fantasytest's stream contract.
func TestServerResponseCassettes(t *testing.T) {
	var streamed, whole int
	for _, c := range serverCassettes(t) {
		for i := range c.interactions {
			in := &c.interactions[i]
			if !strings.HasSuffix(in.Request.URL, DefaultPath) || in.Response.Code < 200 || in.Response.Code >= 300 {
				continue
			}
			req, err := decodeReq([]byte(in.Request.Body))
			if err != nil {
				t.Fatalf("%s interaction %d: %v", c.file, i, err)
			}
			name := fmt.Sprintf("%s interaction %d", c.file, i)
			body := in.ResponseBody()
			want := serverEvents(t, body, in.IsStream(), req.Model)
			t.Run(name, func(t *testing.T) {
				if in.IsStream() {
					streamed++
					var id string
					for _, ev := range want {
						if ev.Kind == fantasy.EventStart && ev.Info != nil {
							id = ev.Info.ID
						}
					}
					var out strings.Builder
					e := NewStreamEncoder(&out, EncodeOptions{ID: id})
					for _, ev := range want {
						if err := e.Event(ev); err != nil {
							t.Fatalf("encoding %+v: %v", ev, err)
						}
					}
					got := reencoded(t, out.String(), req.Model, true)
					// delta by delta: a stream's deltas are the encoder's input
					checkEvents(t, want, got, true)
					return
				}
				whole++
				encoded, err := EncodeResponse(gather(t, want), EncodeOptions{})
				if err != nil {
					t.Fatal(err)
				}
				checkEvents(t, want, reencoded(t, string(encoded), req.Model, false), true)
			})
		}
	}
	if streamed != 72 || whole != 16 {
		t.Fatalf("got %d streamed and %d whole replies, want 72 and 16", streamed, whole)
	}
	t.Logf("re-encoded %d streamed and %d whole recorded replies", streamed, whole)
}

// reencoded reads body back as the v2 client does, checking the contract.
func reencoded(t *testing.T, body string, model string, streamed bool) []fantasy.Event {
	t.Helper()
	var out []fantasy.Event
	m := fantasytest.Check(t, API, serverClient([]byte(body), streamed))
	for ev, err := range m.Stream(t.Context(), &fantasy.Request{Model: model}) {
		if err != nil {
			t.Fatalf("client rejected the re-encoded stream: %v\n%s", err, body)
		}
		out = append(out, ev)
	}
	return out
}
