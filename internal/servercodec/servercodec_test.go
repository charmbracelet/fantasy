package servercodec_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/internal/servercodec"
)

// flushWriter is an http.ResponseWriter that counts Flush() calls.
type flushWriter struct {
	buf     bytes.Buffer
	flushes int
}

func (w *flushWriter) Write(b []byte) (int, error) { return w.buf.Write(b) }
func (w *flushWriter) Flush()                      { w.flushes++ }
func (w *flushWriter) Header() http.Header         { return http.Header{} }
func (w *flushWriter) WriteHeader(int)             {}

// flushErrWriter counts Flush() error calls and reports err from them.
type flushErrWriter struct {
	buf     bytes.Buffer
	flushes int
	err     error
}

func (w *flushErrWriter) Write(b []byte) (int, error) { return w.buf.Write(b) }
func (w *flushErrWriter) Flush() error                { w.flushes++; return w.err }

// unwrapHTTP tracks an inner writer through Unwrap() http.ResponseWriter,
// implementing only Write and Unwrap itself.
type unwrapHTTP struct {
	w     io.Writer
	inner http.ResponseWriter
}

func (u unwrapHTTP) Write(b []byte) (int, error) { return u.w.Write(b) }
func (u unwrapHTTP) Unwrap() http.ResponseWriter { return u.inner }

// unwrapIO tracks an inner writer through Unwrap() io.Writer.
type unwrapIO struct {
	w     io.Writer
	inner io.Writer
}

func (u unwrapIO) Write(b []byte) (int, error) { return u.w.Write(b) }
func (u unwrapIO) Unwrap() io.Writer           { return u.inner }

// selfUnwrap never leads anywhere: its Unwrap returns itself.
type selfUnwrap struct{}

func (s selfUnwrap) Write(b []byte) (int, error) { return len(b), nil }
func (s selfUnwrap) Unwrap() io.Writer           { return s }

func TestNewFlusherUnwrap(t *testing.T) {
	t.Run("Flush through Unwrap() http.ResponseWriter", func(t *testing.T) {
		inner := &flushWriter{}
		f := servercodec.NewFlusher(unwrapHTTP{w: io.Discard, inner: inner})
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		if inner.flushes != 1 {
			t.Fatalf("Flush did not reach the unwrapped writer: %d", inner.flushes)
		}
		// sse.Writer only flushes the direct writer, so AfterEvent must
		// flush the unwrapped one too.
		if err := f.AfterEvent(); err != nil {
			t.Fatal(err)
		}
		if inner.flushes != 2 {
			t.Fatalf("AfterEvent did not flush the unwrapped writer: %d", inner.flushes)
		}
	})
	t.Run("Flush through Unwrap() io.Writer", func(t *testing.T) {
		inner := &flushWriter{}
		f := servercodec.NewFlusher(unwrapIO{w: io.Discard, inner: inner})
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := f.AfterEvent(); err != nil {
			t.Fatal(err)
		}
		if inner.flushes != 2 {
			t.Fatalf("flushes = %d, want 2 (Flush and AfterEvent)", inner.flushes)
		}
	})
	t.Run("Flush() error through Unwrap", func(t *testing.T) {
		sentinel := errors.New("flush failed")
		inner := &flushErrWriter{err: sentinel}
		f := servercodec.NewFlusher(unwrapIO{w: io.Discard, inner: inner})
		if err := f.Flush(); !errors.Is(err, sentinel) {
			t.Fatalf("Flush error = %v, want %v", err, sentinel)
		}
		if err := f.AfterEvent(); !errors.Is(err, sentinel) {
			t.Fatalf("AfterEvent error = %v, want %v", err, sentinel)
		}
		if inner.flushes != 2 {
			t.Fatalf("flushes = %d, want 2", inner.flushes)
		}
	})
	t.Run("mixed chain", func(t *testing.T) {
		inner := &flushWriter{}
		mid := unwrapIO{w: io.Discard, inner: inner}
		f := servercodec.NewFlusher(unwrapHTTP{w: io.Discard, inner: rwWriter{unwrapIO{w: io.Discard, inner: mid}}})
		if err := f.AfterEvent(); err != nil {
			t.Fatal(err)
		}
		if inner.flushes != 1 {
			t.Fatalf("flush through a mixed chain = %d, want 1", inner.flushes)
		}
	})
	t.Run("nil Unwrap", func(t *testing.T) {
		f := servercodec.NewFlusher(unwrapHTTP{w: io.Discard, inner: nil})
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := f.AfterEvent(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("direct Flush is not double-flushed", func(t *testing.T) {
		w := &flushWriter{}
		f := servercodec.NewFlusher(w)
		if err := f.AfterEvent(); err != nil {
			t.Fatal(err)
		}
		if w.flushes != 0 {
			t.Fatalf("AfterEvent flushed a directly flushable writer sse.Writer already flushes: %d", w.flushes)
		}
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		if w.flushes != 1 {
			t.Fatalf("Flush = %d, want 1", w.flushes)
		}
	})
	t.Run("cycle terminates", func(t *testing.T) {
		f := servercodec.NewFlusher(selfUnwrap{})
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := f.AfterEvent(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("bounded depth", func(t *testing.T) {
		inner := &flushWriter{}
		var w io.Writer = inner
		for range 16 {
			w = unwrapIO{w: io.Discard, inner: w}
		}
		if err := servercodec.NewFlusher(w).Flush(); err != nil {
			t.Fatal(err)
		}
		if inner.flushes != 1 {
			t.Fatalf("flusher 16 hops down not found: %d", inner.flushes)
		}
		w = unwrapIO{w: io.Discard, inner: w} // 17 hops: past the bound
		if err := servercodec.NewFlusher(w).Flush(); err != nil {
			t.Fatal(err)
		}
		if inner.flushes != 1 {
			t.Fatalf("walk went past its bound: %d", inner.flushes)
		}
	})
}

// rwWriter adapts an io.Writer to http.ResponseWriter without flushing.
type rwWriter struct{ w io.Writer }

func (r rwWriter) Write(b []byte) (int, error) { return r.w.Write(b) }
func (r rwWriter) Header() http.Header         { return http.Header{} }
func (r rwWriter) WriteHeader(int)             {}
func (r rwWriter) Unwrap() io.Writer           { return r.w }

// TestNewFlusherResponsesEncoder proves a tracked writer that only
// implements Write and Unwrap() http.ResponseWriter is flushed after every
// event of a Responses stream.
func TestNewFlusherResponsesEncoder(t *testing.T) {
	inner := &flushWriter{}
	var out bytes.Buffer
	w := unwrapHTTP{w: &out, inner: inner}
	e := responses.NewStreamEncoder(w, responses.StreamOptions{ID: "resp_x", Model: "gpt-x"})
	if err := e.Start(fantasy.ResponseInfo{}); err != nil {
		t.Fatal(err)
	}
	if inner.flushes == 0 {
		t.Fatal("Start did not flush through Unwrap")
	}
	events := []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "Hello"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "Hello"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	for _, ev := range events {
		var err error
		if ev.Kind == fantasy.EventFinish {
			err = e.Finish(ev)
		} else {
			err = e.Event(ev)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(out.String(), `"type":"response.completed"`) {
		t.Fatalf("stream did not complete:\n%s", out.String())
	}
	// Every emitted event flushes: created, in_progress, item added,
	// content part added, delta, text done, part done, item done, completed.
	if inner.flushes < 9 {
		t.Fatalf("only %d flushes reached the unwrapped writer:\n%s", inner.flushes, out.String())
	}
}
