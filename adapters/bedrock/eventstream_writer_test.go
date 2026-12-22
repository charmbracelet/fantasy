package bedrock

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/converse"
)

type eventStreamWriterEvent struct {
	typ     string
	payload []byte
}

func readEventStreamWriterEvents(t *testing.T, wire []byte) []eventStreamWriterEvent {
	t.Helper()
	var events []eventStreamWriterEvent
	f := frames{r: bytes.NewReader(wire)}
	for f.next() {
		if got := string(f.header(":content-type")); got != "application/json" {
			t.Fatalf("content type %q", got)
		}
		if got := string(f.header(":message-type")); got != "event" {
			t.Fatalf("message type %q", got)
		}
		events = append(events, eventStreamWriterEvent{
			typ:     string(f.header(":event-type")),
			payload: bytes.Clone(f.payload),
		})
	}
	if !errors.Is(f.err, io.EOF) {
		t.Fatalf("read frames: %v", f.err)
	}
	return events
}

func TestEventStreamWriterRoundTrip(t *testing.T) {
	tests := []eventStreamWriterEvent{
		{typ: "empty", payload: []byte{}},
		{typ: "one", payload: []byte{0}},
		{typ: "three-binary", payload: []byte{0, 0xff, 0x80}},
		{typ: "four", payload: []byte{1, 2, 3, 4}},
		{typ: "five", payload: []byte("hello")},
		{typ: "thousand-binary", payload: bytes.Repeat([]byte{0, 1, 0xfe, 0xff}, 250)},
		{typ: "utf8-json", payload: []byte(`{"text":"Olá 👋 世界","snowman":"☃"}`)},
	}
	var wire bytes.Buffer
	w := NewEventStreamWriter(&wire)
	for _, event := range tests {
		if err := w.Write(event.typ, event.payload); err != nil {
			t.Fatalf("Write(%q, %d bytes): %v", event.typ, len(event.payload), err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	got := readEventStreamWriterEvents(t, wire.Bytes())
	if len(got) != len(tests) {
		t.Fatalf("got %d events, want %d", len(got), len(tests))
	}
	for i := range tests {
		if got[i].typ != tests[i].typ || !bytes.Equal(got[i].payload, tests[i].payload) {
			t.Errorf("event %d: got (%q, %x), want (%q, %x)", i, got[i].typ, got[i].payload, tests[i].typ, tests[i].payload)
		}
	}
}

func TestEventStreamWriterRecordedConverseBytes(t *testing.T) {
	const path = "../../testdata/cassettes/v2/converse-nova-micro/text.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var recording []struct {
		Request struct {
			URL string `json:"url"`
		} `json:"request"`
		Response struct {
			Body64 []byte `json:"body_base64"`
		} `json:"response"`
	}
	if err := json.Unmarshal(raw, &recording); err != nil {
		t.Fatal(err)
	}
	var recorded []byte
	for _, interaction := range recording {
		if strings.Contains(interaction.Request.URL, "/converse-stream") && len(interaction.Response.Body64) > 0 {
			recorded = interaction.Response.Body64
			break
		}
	}
	if len(recorded) == 0 {
		t.Fatal("no raw ConverseStream response in recording")
	}

	events := readEventStreamWriterEvents(t, recorded)
	if len(events) == 0 {
		t.Fatal("recording has no events")
	}
	var wire bytes.Buffer
	w := NewEventStreamWriter(&wire)
	for _, event := range events {
		if err := w.Write(event.typ, event.payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wire.Bytes(), recorded) {
		t.Fatalf("re-framed recording differs: got %d bytes, want %d", wire.Len(), len(recorded))
	}
}

func TestEventStreamWriterBackToBack(t *testing.T) {
	var wire bytes.Buffer
	w := NewEventStreamWriter(&wire)
	if err := w.Write("first", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := w.Write("second", []byte("two")); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	got := readEventStreamWriterEvents(t, wire.Bytes())
	if len(got) != 2 || got[0].typ != "first" || got[1].typ != "second" ||
		string(got[0].payload) != "one" || string(got[1].payload) != "two" {
		t.Fatalf("got %#v", got)
	}
}

// TestEventStreamWriterWriteExceptionRoundTrip: WriteException frames an
// exception message, which the Converse stream reader (the same decoder
// converseEvents builds) reads back as an exception frame and classifies
// by its :exception-type. Before, the writer could only frame events, so
// a Converse server could not end a stream with an exception.
func TestEventStreamWriterWriteExceptionRoundTrip(t *testing.T) {
	const payload = `{"message":"Too many requests, please wait before trying again."}`
	var wire bytes.Buffer
	w := NewEventStreamWriter(&wire)
	if err := w.WriteException("throttlingException", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}

	// On the wire it is an exception frame, not an event.
	f := frames{r: bytes.NewReader(wire.Bytes())}
	if !f.next() {
		t.Fatalf("reader rejected the exception frame: %v", f.err)
	}
	for name, want := range map[string]string{
		":message-type":   "exception",
		":exception-type": "throttlingException",
		":content-type":   "application/json",
	} {
		if got := string(f.header(name)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if got := f.header(":event-type"); got != nil {
		t.Errorf("exception frame carries :event-type %q", got)
	}
	if string(f.payload) != payload {
		t.Errorf("payload %s", f.payload)
	}
	if f.next() || !errors.Is(f.err, io.EOF) {
		t.Fatalf("extra frame or error: %v", f.err)
	}

	// The Converse reader ends the stream with the classified error.
	d := converseEvents(&http.Response{Body: io.NopCloser(bytes.NewReader(wire.Bytes()))}).(*decoder)
	if d.Next() {
		t.Fatalf("exception frame decoded as event %q", d.Event())
	}
	fe, ok := errors.AsType[*fantasy.Error](d.Err())
	if !ok || fe.Kind != fantasy.ErrRateLimit || fe.Code != "throttlingException" ||
		fe.API != converse.API || fe.Message != "Too many requests, please wait before trying again." {
		t.Fatalf("exception read back as %#v", d.Err())
	}
}

// TestEventStreamWriterExceptionAfterEvent: an exception can follow events
// in one stream, and the reader yields the events before it.
func TestEventStreamWriterExceptionAfterEvent(t *testing.T) {
	var wire bytes.Buffer
	w := NewEventStreamWriter(&wire)
	if err := w.Write("messageStart", []byte(`{"role":"assistant"}`)); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteException("validationException", []byte(`{"message":"bad"}`)); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	d := newDecoder(bytes.NewReader(wire.Bytes()), converse.API)
	d.raw = true
	var events []string
	for d.Next() {
		events = append(events, string(d.Event()))
	}
	if strings.Join(events, ",") != "messageStart" {
		t.Fatalf("events %q", events)
	}
	fe, ok := errors.AsType[*fantasy.Error](d.Err())
	if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Code != "validationException" {
		t.Fatalf("exception read back as %v", d.Err())
	}
}

func TestEventStreamWriterBoundsAndValidation(t *testing.T) {
	// The reader's 16 MiB ceiling is below uint32's limit. Checking sizes as
	// uint64 before converting also rejects inputs beyond the 32-bit format.
	if _, _, err := eventStreamFrameSize(":event-type", "event", 1, uint64(math.MaxUint32)+1); err == nil {
		t.Fatal("frame size wrapped for a payload beyond uint32")
	}

	var wire bytes.Buffer
	w := NewEventStreamWriter(&wire)
	if err := w.Write("too-large", make([]byte, maxMessage)); err == nil {
		t.Fatal("oversized payload was accepted")
	}
	if err := w.Write(strings.Repeat("x", 1<<16), nil); err == nil {
		t.Fatal("oversized string header value was accepted")
	}
	for _, eventType := range []string{"caf\u00e9", "event\u0080", string([]byte{0xff})} {
		if err := w.Write(eventType, nil); err == nil {
			t.Errorf("non-ASCII event type %q was accepted", eventType)
		}
	}
	if err := w.WriteException(strings.Repeat("x", 1<<16), nil); err == nil {
		t.Fatal("oversized exception type was accepted")
	}
	for _, exceptionType := range []string{"caf\u00e9", "exception\u0080", string([]byte{0xff})} {
		if err := w.WriteException(exceptionType, nil); err == nil {
			t.Errorf("non-ASCII exception type %q was accepted", exceptionType)
		}
	}
	if wire.Len() != 0 {
		t.Fatalf("validation errors wrote %d bytes", wire.Len())
	}

	// Validation failures do not poison the writer.
	if err := w.Write("valid", []byte("payload")); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	got := readEventStreamWriterEvents(t, wire.Bytes())
	if len(got) != 1 || got[0].typ != "valid" || string(got[0].payload) != "payload" {
		t.Fatalf("got %#v", got)
	}
}

type eventStreamFailWriter struct{ err error }

func (w eventStreamFailWriter) Write([]byte) (int, error) { return 0, w.err }

func TestEventStreamWriterWriteErrorIsSticky(t *testing.T) {
	want := errors.New("write failed")
	w := NewEventStreamWriter(eventStreamFailWriter{want})
	if err := w.Write("event", []byte("payload")); err != nil {
		t.Fatalf("buffered Write: %v", err)
	}
	if err := w.Flush(); !errors.Is(err, want) {
		t.Fatalf("Flush error %v, want %v", err, want)
	}
	if err := w.Write("next", nil); !errors.Is(err, want) {
		t.Fatalf("Write after failure = %v, want sticky %v", err, want)
	}
	if err := w.WriteException("throttlingException", nil); !errors.Is(err, want) {
		t.Fatalf("WriteException after failure = %v, want sticky %v", err, want)
	}
	if err := w.Flush(); !errors.Is(err, want) {
		t.Fatalf("Flush after failure = %v, want sticky %v", err, want)
	}
}

func TestEventStreamWriterAllocations(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 200)
	w := NewEventStreamWriter(io.Discard)
	if err := w.Write("contentBlockDelta", payload); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(1000, func() {
		if err := w.Write("contentBlockDelta", payload); err != nil {
			panic(err)
		}
	})
	if allocs > 1 {
		t.Fatalf("got %f allocations per frame, want at most 1", allocs)
	}
}

func FuzzEventStreamWriter(f *testing.F) {
	f.Add("contentBlockDelta", []byte(`{"text":"hello"}`))
	f.Add("", []byte(nil))
	f.Add("caf\u00e9", []byte("{}"))
	f.Add("binary", []byte{0, 0xff, 0x80, 1})
	f.Add(strings.Repeat("x", 1<<16), []byte("{}"))
	f.Fuzz(func(t *testing.T, eventType string, payload []byte) {
		if len(payload) > 1<<20 {
			return
		}
		var wire bytes.Buffer
		w := NewEventStreamWriter(&wire)
		err := w.Write(eventType, payload)
		ascii := true
		for i := range len(eventType) {
			ascii = ascii && eventType[i] < 0x80
		}
		if !ascii || len(eventType) > 1<<16-1 {
			if err == nil {
				t.Fatal("invalid event type was accepted")
			}
			return
		}
		if err != nil {
			t.Fatalf("valid event failed: %v", err)
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		raw := wire.Bytes()
		r := frames{r: bytes.NewReader(raw)}
		if !r.next() {
			t.Fatalf("reader rejected writer output: %v", r.err)
		}
		if string(r.header(":event-type")) != eventType || !bytes.Equal(r.payload, payload) ||
			string(r.header(":content-type")) != "application/json" || string(r.header(":message-type")) != "event" {
			t.Fatalf("round trip changed event %q or payload %x", eventType, payload)
		}
		if r.next() || !errors.Is(r.err, io.EOF) {
			t.Fatalf("extra frame or error: %v", r.err)
		}

		truncated := 1 + len(payload)%(len(raw)-1)
		r = frames{r: bytes.NewReader(raw[:truncated])}
		if r.next() || r.err == nil {
			t.Fatal("reader accepted a truncated frame")
		}
		corrupted := bytes.Clone(raw)
		corrupted[len(payload)%len(corrupted)] ^= 1
		r = frames{r: bytes.NewReader(corrupted)}
		if r.next() || r.err == nil {
			t.Fatal("reader accepted a corrupted frame")
		}
	})
}

func BenchmarkEventStreamWriter200(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 200)
	w := NewEventStreamWriter(io.Discard)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := w.Write("contentBlockDelta", payload); err != nil {
			b.Fatal(err)
		}
		if err := w.Flush(); err != nil {
			b.Fatal(err)
		}
	}
}
