package sse

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

type ev struct{ event, data string }

func readAll(r io.Reader) ([]ev, error) {
	s := NewReader(r)
	var out []ev
	for s.Next() {
		out = append(out, ev{string(s.Event()), string(s.Data())})
	}
	return out, s.Err()
}

// errAfter yields s, then err instead of EOF.
type errAfter struct {
	s   string
	err error
}

func (e *errAfter) Read(p []byte) (int, error) {
	if e.s == "" {
		return 0, e.err
	}
	n := copy(p, e.s)
	e.s = e.s[n:]
	return n, nil
}

// TestTransportErrorDropsPartial: a connection that dies mid-line must
// not dispatch the half line as an event (every decoder would report it
// as a malformed, non-retryable chunk); Err carries the cause instead.
func TestTransportErrorDropsPartial(t *testing.T) {
	for name, in := range map[string]string{
		"partial data line":        "data: {\"a\":1}\n\ndata: {\"choices\":[{\"del",
		"complete line, no blank":  "data: {\"a\":1}\n\ndata: {\"b\":2}\n",
		"partial after event line": "data: {\"a\":1}\n\nevent: e\ndata: x",
	} {
		got, err := readAll(&errAfter{s: in, err: io.ErrUnexpectedEOF})
		if len(got) != 1 || got[0].data != `{"a":1}` {
			t.Errorf("%s: dispatched %q", name, got)
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s: Err = %v, want io.ErrUnexpectedEOF", name, err)
		}
	}
	// The error is sticky and Next stays false.
	s := NewReader(&errAfter{s: "data: x", err: io.ErrUnexpectedEOF})
	for range 3 {
		if s.Next() {
			t.Fatal("Next true after a transport error")
		}
	}
	if !errors.Is(s.Err(), io.ErrUnexpectedEOF) {
		t.Errorf("Err = %v", s.Err())
	}
	// A long partial line (past the buffer) is dropped too.
	got, err := readAll(&errAfter{s: "data: " + strings.Repeat("x", 10<<10), err: io.ErrUnexpectedEOF})
	if len(got) != 0 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("long partial: %d events, %v", len(got), err)
	}
}

// TestCleanEOFFlushesUnterminated documents the deliberate deviation
// from the spec: servers end with `data: [DONE]` and no blank line.
func TestCleanEOFFlushesUnterminated(t *testing.T) {
	for _, in := range []string{"data: [DONE]", "data: [DONE]\n", "data: [DONE]\r"} {
		got, err := readAll(strings.NewReader(in))
		if err != nil || !slices.Equal(got, []ev{{"", "[DONE]"}}) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

func TestCROnlyLineEndings(t *testing.T) {
	for _, c := range []struct {
		name, in string
		want     []ev
	}{
		{"cr only", "event: e\rdata: a\r\r", []ev{{"e", "a"}}},
		{"two events", "event: e\rdata: a\r\rdata: b\r\r", []ev{{"e", "a"}, {"", "b"}}},
		{"cr then lf event", "data: a\r\rdata: b\n\n", []ev{{"", "a"}, {"", "b"}}},
		{"crlf", "data: a\r\n\r\n", []ev{{"", "a"}}},
		{"crcrlf is two terminators", "data: a\r\r\ndata: b\n\n", []ev{{"", "a"}, {"", "b"}}},
		{"mixed in one event", "data: a\rdata: b\ndata: c\r\n\n", []ev{{"", "a\nb\nc"}}},
		{"cr at end of input", "data: a\r", []ev{{"", "a"}}},
		{"cr cr at end of input", "data: a\r\r", []ev{{"", "a"}}},
	} {
		for mode, wrap := range map[string]func(io.Reader) io.Reader{
			"whole":   func(r io.Reader) io.Reader { return r },
			"onebyte": iotest.OneByteReader,
			"half":    iotest.HalfReader,
		} {
			got, err := readAll(wrap(strings.NewReader(c.in)))
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("%s [%s]: got %q err %v, want %q", c.name, mode, got, err, c.want)
			}
		}
	}
}

// A lone CR that ends one read must not make the reader wait for the next
// byte before dispatching the event it terminated.
func TestCRDispatchesWithoutWaiting(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	s := NewReader(pr)
	go func() { pw.Write([]byte("data: a\r\r")) }()
	done := make(chan bool)
	go func() { done <- s.Next() }()
	select {
	case ok := <-done:
		if !ok || string(s.Data()) != "a" {
			t.Fatalf("Next = %v data %q", ok, s.Data())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Next waited for a byte after the CR")
	}
	pw.Close()
}

func TestLeadingBOM(t *testing.T) {
	for _, c := range []struct {
		name, in string
		want     []ev
	}{
		{"bom", "\ufeffdata: a\n\n", []ev{{"", "a"}}},
		{"bom event", "\ufeffevent: e\ndata: a\n\n", []ev{{"e", "a"}}},
		{"only once", "\ufeffdata: a\n\n\ufeffdata: b\n\n", []ev{{"", "a"}}},
		{"not in the middle of data", "data: \ufeffa\n\n", []ev{{"", "\ufeffa"}}},
		{"bom before comment", "\ufeff: hi\ndata: a\n\n", []ev{{"", "a"}}},
		{"bom, empty first line", "\ufeff\ndata: a\n\n", []ev{{"", "a"}}},
		{"second line not stripped", "data: a\n\ufeffdata: b\n\n", []ev{{"", "a"}}},
	} {
		for mode, wrap := range map[string]func(io.Reader) io.Reader{
			"whole":   func(r io.Reader) io.Reader { return r },
			"onebyte": iotest.OneByteReader,
			"half":    iotest.HalfReader,
		} {
			got, err := readAll(wrap(strings.NewReader(c.in)))
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("%s [%s]: got %q err %v, want %q", c.name, mode, got, err, c.want)
			}
		}
	}
}

// TestSplitReads cuts the input at every awkward place: inside CRLF,
// inside a multibyte rune, after a lone CR, and with a CR landing as the
// 4096th byte of the buffer.
func TestSplitReads(t *testing.T) {
	pad := strings.Repeat("x", 4096-len("data: ")-1)
	for _, c := range []struct {
		name, in string
		want     []ev
	}{
		{"crlf", "data: a\r\ndata: b\r\n\r\n", []ev{{"", "a\nb"}}},
		{"rune", "data: \u00e9\U0001F600\u20ac\r\n\r\n", []ev{{"", "\u00e9\U0001F600\u20ac"}}},
		{"lone cr", "data: a\rdata: b\r\r", []ev{{"", "a\nb"}}},
		{"lone cr then byte", "data: a\rx: y\rdata: b\n\n", []ev{{"", "a\nb"}}},
		{"cr at byte 4096, crlf", "data: " + pad + "\r\n\r\ndata: b\r\n\r\n", []ev{{"", pad}, {"", "b"}}},
		{"cr at byte 4096, lone", "data: " + pad + "\r\rdata: b\r\r", []ev{{"", pad}, {"", "b"}}},
		{"cr at byte 4096, lone then x", "data: " + pad + "\rdata: b\n\n", []ev{{"", pad + "\nb"}}},
		{"lf at byte 4096", "data: " + pad + "x\n\ndata: b\n\n", []ev{{"", pad + "x"}, {"", "b"}}},
		{"line spans buffers", "data: " + strings.Repeat("y", 9000) + "\r\n\r\n", []ev{{"", strings.Repeat("y", 9000)}}},
		{"bom then crlf", "\ufeffdata: a\r\n\r\n", []ev{{"", "a"}}},
	} {
		for mode, wrap := range map[string]func(io.Reader) io.Reader{
			"whole":   func(r io.Reader) io.Reader { return r },
			"onebyte": iotest.OneByteReader,
			"half":    iotest.HalfReader,
			"dataerr": iotest.DataErrReader,
		} {
			got, err := readAll(wrap(strings.NewReader(c.in)))
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("%s [%s]: got %d events err %v, want %d", c.name, mode, len(got), err, len(c.want))
				continue
			}
			if got[0].data != c.want[0].data {
				t.Errorf("%s [%s]: first event data differs", c.name, mode)
			}
		}
	}
}

// FuzzReaderSplits: how the transport slices the bytes must not change
// the events.
func FuzzReaderSplits(f *testing.F) {
	f.Add([]byte("\xef\xbb\xbfevent: e\rdata: a\r\r\ndata: b\r\n\r\n"))
	f.Add([]byte("data: a\r"))
	f.Fuzz(func(t *testing.T, b []byte) {
		want, werr := readAll(strings.NewReader(string(b)))
		for _, wrap := range []func(io.Reader) io.Reader{iotest.OneByteReader, iotest.HalfReader} {
			got, err := readAll(wrap(strings.NewReader(string(b))))
			if !slices.Equal(got, want) || (err == nil) != (werr == nil) {
				t.Fatalf("split reads differ: %q vs %q (%v, %v)", got, want, err, werr)
			}
		}
	})
}
