package jsonw

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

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
		{"text/plain SSE is a stream", "text/plain", "data: x\n\n", true, true},
		{"octet-stream SSE", "application/octet-stream", ": ping\n\ndata: x\n\n", true, true},
		{"ndjson SSE", "application/x-ndjson", "event: e\ndata: x\n\n", true, true},
		{"html type SSE", "text/html", "retry: 5\n\n", true, true},
		{"text/plain HTML page is a reply", "text/plain", "<html>", true, false},
		{"text/plain JSON is a reply", "text/plain", `{"error":1}`, true, false},
		{"text/plain, no sniff", "text/plain", "data: x\n\n", false, false},
		{"problem+json is sniffed", "application/problem+json", "id: 1\ndata: x\n\n", true, true},
		{"leading LF", "", "\ndata: x\n\n", true, true},
		{"leading CRLF", "", "\r\ndata: x\n\n", true, true},
		{"leading CR", "text/plain", "\rdata: x\n\n", true, true},
		{"BOM, blank lines, field", "", "\xef\xbb\xbf\n\r\nid: 1\n", true, true},
		{"blank lines, then JSON", "", "\n\n{\"a\":1}", true, false},
		{"blank lines, then a word", "text/plain", "\n\nretries exhausted", true, false},
		{"only blank lines", "", "\n\n\n", true, false},
		{"idle is not id", "", "idle", true, false},
		{"field name without colon", "", "data\n", true, true},
		{"space first is not a field", "", " data: x", true, false},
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

// TestFramingDoesNotWaitForTheBody: the sniff reads only what decides, so
// the first event of a live stream is not held until 512 bytes arrive.
func TestFramingDoesNotWaitForTheBody(t *testing.T) {
	for _, first := range []string{"data:", "\n: ", "\xef\xbb\xbfid:", "{"} {
		pr, pw := io.Pipe()
		go pw.Write([]byte(first)) // then nothing more: the server is idle
		done := make(chan bool)
		go func() { _, s := Framing(http.Header{}, pr, true); done <- s }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Errorf("%q: Framing waits for more of the body", first)
		}
		pw.Close()
	}
}

func TestHeadErrorEmpty(t *testing.T) {
	for _, body := range []string{"", " \n"} {
		h := &Head{R: strings.NewReader(body)}
		io.ReadAll(h)
		fe := h.Error("x", io.EOF)
		if fe.Kind != fantasy.ErrTransient || !strings.Contains(fe.Error(), "empty") {
			t.Errorf("%q: %v (kind %v)", body, fe, fe.Kind)
		}
	}
}

// FuzzFraming: whatever the body and however it arrives, the reader
// Framing returns yields the body unchanged, and the verdict does not
// depend on how the bytes were split.
func FuzzFraming(f *testing.F) {
	for _, s := range []string{"data: x\n\n", "\n\ndata:", "\xef\xbb\xbf: hi", "<html>", "", "da", "\r", "retry", "idle"} {
		f.Add(s, "")
		f.Add(s, "text/plain")
	}
	f.Fuzz(func(t *testing.T, body, ct string) {
		h := http.Header{}
		h.Set("Content-Type", ct)
		var want bool
		for i, wrap := range []func(io.Reader) io.Reader{func(r io.Reader) io.Reader { return r }, iotest.OneByteReader, iotest.DataErrReader} {
			r, stream := Framing(h, wrap(strings.NewReader(body)), true)
			b, err := io.ReadAll(r)
			if err != nil || string(b) != body {
				t.Fatalf("body changed: %q -> %q (%v)", body, b, err)
			}
			if i == 0 {
				want = stream
			} else if stream != want {
				t.Fatalf("verdict depends on splitting: %v vs %v for %q", want, stream, body)
			}
		}
	})
}
