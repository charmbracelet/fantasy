package jsonw

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"charm.land/fantasy/v2"
)

func TestIsEventStream(t *testing.T) {
	for ct, want := range map[string]bool{
		"text/event-stream":                 true,
		"Text/Event-Stream":                 true,
		"text/event-stream; charset=utf-8":  true,
		" text/event-stream ;charset=utf-8": true,
		"application/vnd.x+event-stream":    true,
		"application/json":                  false,
		"application/problem+json":          false,
		"text/plain":                        false,
		"text/html; charset=utf-8":          false,
		"text/event-streams":                false,
		"+event-stream":                     false,
		"":                                  false,
		"text/event-stream-x":               false,
	} {
		if got := IsEventStream(ct); got != want {
			t.Errorf("IsEventStream(%q) = %v, want %v", ct, got, want)
		}
	}
}

func TestFraming(t *testing.T) {
	for _, c := range []struct {
		name, ct, body string
		sniff, stream  bool
	}{
		{"stream type", "text/event-stream", "{}", true, true},
		{"json type", "application/json", "data: x", true, false},
		{"text/plain is a reply", "text/plain", "data: x\n\n", true, false},
		{"no type, data", "", "data: x\n\n", true, true},
		{"no type, event", "", "event: e\ndata: x\n\n", true, true},
		{"no type, comment", "", ": ping\n\n", true, true},
		{"no type, BOM", "", "\xef\xbb\xbfdata: x\n\n", true, true},
		{"no type, split field", "", "da", true, true},
		{"no type, json", "", `{"a":1}`, true, false},
		{"no type, html", "", "<html>", true, false},
		{"no type, word that starts like a field", "", "database down", true, false},
		{"no type, empty", "", "", true, false},
		{"no type, no sniff", "", "data: x\n\n", false, false},
	} {
		h := http.Header{}
		if c.ct != "" {
			h.Set("Content-Type", c.ct)
		}
		for _, wrap := range []func(io.Reader) io.Reader{func(r io.Reader) io.Reader { return r }, iotest.OneByteReader} {
			r, stream := Framing(h, wrap(strings.NewReader(c.body)), c.sniff)
			b, _ := io.ReadAll(r)
			if stream != c.stream || string(b) != c.body {
				t.Errorf("%s: stream=%v body=%q, want %v %q", c.name, stream, b, c.stream, c.body)
			}
		}
	}
}

func TestSnippet(t *testing.T) {
	if got := Snippet([]byte("  <html>\x00\x01bad\x7f</html>\n")); got != "<html>??bad?</html>" {
		t.Errorf("control bytes: %q", got)
	}
	long := strings.Repeat("x", 500)
	if got := Snippet([]byte(long)); got != long[:200]+"..." {
		t.Errorf("long body: %d bytes", len(got))
	}
	if got := Snippet([]byte(long[:199])); got != long[:199] {
		t.Errorf("short body cut")
	}
}

func TestHeadError(t *testing.T) {
	h := &Head{R: strings.NewReader("<html>502</html>")}
	io.ReadAll(h)
	fe := h.Error("x", errors.New("jsontext: invalid character '<'"))
	if fe.Kind != fantasy.ErrUnknown || !strings.Contains(fe.Error(), "<html>502") || string(fe.Body) != "<html>502</html>" {
		t.Errorf("not JSON: %v (kind %v)", fe, fe.Kind)
	}
	// A body that ended early is a network error, whatever the decoder says.
	h = &Head{R: strings.NewReader(`{"a":`)}
	io.ReadAll(h)
	if fe := h.Error("x", io.ErrUnexpectedEOF); fe.Kind != fantasy.ErrTransient {
		t.Errorf("truncated: %v", fe.Kind)
	}
	// So is a read error.
	h = &Head{R: iotest.ErrReader(io.ErrClosedPipe)}
	io.ReadAll(h)
	if fe := h.Error("x", errors.New("decode failed")); fe.Kind != fantasy.ErrTransient {
		t.Errorf("read error: %v", fe.Kind)
	}
}
