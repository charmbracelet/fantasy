package wire

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// TestSniff: the verdict on a body's first bytes, and whether more bytes
// could change it. Expectations are written from the SSE grammar, not
// from the code: a comment or a field name followed by ':' or a line end
// is framing, a prefix of one is undecided until the body ends.
func TestSniff(t *testing.T) {
	for _, c := range []struct {
		body   string
		eof    bool
		stream bool
		done   bool
	}{
		{"", false, false, false},
		{"", true, false, true},
		{":", false, true, true},
		{": ping", false, true, true},
		{"data:", false, true, true},
		{"data: x", false, true, true},
		{"data\n", false, true, true},
		{"data\r", false, true, true},
		{"event: e", false, true, true},
		{"id: 1", false, true, true},
		{"retry: 5", false, true, true},
		{"data", false, false, false},
		{"data", true, true, true},
		{"da", false, false, false},
		{"da", true, true, true},
		{"d", true, true, true},
		{"idle", false, false, true},
		{"database down", false, false, true},
		{"{\"a\":1}", false, false, true},
		{"<html>", false, false, true},
		{" data: x", false, false, true},
		{"\ndata: x", false, true, true},
		{"\r\ndata: x", false, true, true},
		{"\rdata: x", false, true, true},
		{"\n\n", false, false, false},
		{"\n\n", true, false, true},
		{"\xef\xbb\xbfdata: x", false, true, true},
		{"\xef\xbb\xbf", false, false, false},
		{"\xef\xbb\xbf", true, false, true},
		{"\xef\xbb", false, false, false},
		{"\xef\xbb", true, false, true},
		{"\xef", true, false, true},
		{"\xef\xbb\xbf\n\r\nid: 1", false, true, true},
	} {
		stream, done := sniffSSE([]byte(c.body), c.eof)
		if stream != c.stream || done != c.done {
			t.Errorf("sniffSSE(%q, eof=%v) = %v, %v; want %v, %v", c.body, c.eof, stream, done, c.stream, c.done)
		}
	}
}

// TestSniffSplit: however the bytes arrive, the verdict is the one the
// whole prefix gives, and a decided verdict never changes with more bytes.
func TestSniffSplit(t *testing.T) {
	for _, body := range []string{
		"data: x\n\n", "\n\ndata:", "\xef\xbb\xbf: hi", "<html>", "", "da", "\r", "retry", "idle",
		"\xef\xbb\xbf\n\r\nid: 1\n", "event: e\ndata: x\n\n",
	} {
		wantStream, _ := sniffSSE([]byte(body), true)
		for i := 0; i <= len(body); i++ {
			stream, done := sniffSSE([]byte(body[:i]), i == len(body))
			if done && stream != wantStream {
				t.Errorf("%q: prefix %q decided %v, whole body %v", body, body[:i], stream, wantStream)
			}
			if i == len(body) && !done {
				t.Errorf("%q: undecided at the end of the body", body)
			}
		}
	}
}

// FuzzSniff: a prefix that decides keeps its verdict as bytes arrive, and
// the verdict does not depend on how the body was split.
func FuzzSniff(f *testing.F) {
	for _, s := range []string{"data: x\n\n", "\n\ndata:", "\xef\xbb\xbf: hi", "<html>", "", "da", "\r", "retry", "idle"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		whole, _ := sniffSSE([]byte(body), true)
		for i := 0; i <= len(body); i++ {
			stream, done := sniffSSE([]byte(body[:i]), i == len(body))
			if done && stream != whole {
				t.Fatalf("prefix %q of %q decided %v, whole %v", body[:i], body, stream, whole)
			}
		}
		// Reading through a one-byte reader must give the same answer as
		// reading it whole: sniffSSE sees the same bytes either way.
		b, err := io.ReadAll(iotest.OneByteReader(strings.NewReader(body)))
		if err != nil || string(b) != body {
			t.Fatalf("read changed the body: %v", err)
		}
		if stream, _ := sniffSSE(b, true); stream != whole {
			t.Fatalf("split read decided %v, whole %v", stream, whole)
		}
	})
}
