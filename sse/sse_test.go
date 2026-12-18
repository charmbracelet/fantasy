package sse

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestReader(t *testing.T) {
	in := ": OPENROUTER PROCESSING\n\n" +
		"data: {\"a\":1}\n\n" +
		"event: message_start\r\ndata: x\r\ndata: y\r\n\r\n" +
		"id: 7\nretry: 10\ndata: " + strings.Repeat("z", 70<<10) + "\n\n" +
		"data: [DONE]" // unterminated
	r := NewReader(strings.NewReader(in))
	var got []string
	for r.Next() {
		d := string(r.Data())
		if len(d) > 20 {
			d = d[:3] + "..."
		}
		got = append(got, string(r.Event())+"|"+d)
	}
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
	want := []string{`|{"a":1}`, "message_start|x\ny", "|zzz...", "|[DONE]"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %q", got)
	}
}

// TestReaderComments: with Comments set, comment lines between events
// come out as events of their own; inside an event they are skipped.
func TestReaderComments(t *testing.T) {
	in := ": OPENROUTER PROCESSING\n\n" +
		"data: {\"a\":1}\n" + ": inside\n\n" +
		":ping\n" + "event: e\n" + ": named\n" + "data: x\n\n" +
		":\n"
	for _, comments := range []bool{false, true} {
		r := NewReader(strings.NewReader(in))
		r.Comments = comments
		var got []string
		for r.Next() {
			s := string(r.Event()) + "|" + string(r.Data())
			if r.Comment() {
				s = "comment " + s
			}
			got = append(got, s)
		}
		want := `|{"a":1},e|x`
		if comments {
			want = `comment | OPENROUTER PROCESSING,|{"a":1},comment |ping,e|x,comment |`
		}
		if r.Err() != nil || strings.Join(got, ",") != want {
			t.Errorf("Comments=%v: got %q %v", comments, got, r.Err())
		}
	}
}

func TestWriterReaderRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	w.Comment("ping")
	w.Event("content_block_delta", []byte(`{"t":"hi"}`))
	w.Event("", []byte(`[DONE]`))
	r := NewReader(&buf)
	var got []string
	for r.Next() {
		got = append(got, string(r.Event())+"|"+string(r.Data()))
	}
	if strings.Join(got, ",") != `content_block_delta|{"t":"hi"},|[DONE]` {
		t.Fatalf("got %q", got)
	}
}

func FuzzReader(f *testing.F) {
	f.Add([]byte("data: a\n\nevent: b\ndata: c\n\n"))
	f.Add([]byte(":\n\r\n\ndata"))
	f.Fuzz(func(t *testing.T, b []byte) {
		r := NewReader(bytes.NewReader(b))
		for r.Next() {
			_ = r.Data()
		}
	})
}

func BenchmarkReader(b *testing.B) {
	var buf bytes.Buffer
	for range 1000 {
		buf.WriteString(`data: {"choices":[{"index":0,"delta":{"content":" the quick brown fox"}}]}` + "\n\n")
	}
	in := buf.Bytes()
	b.SetBytes(int64(len(in)))
	b.ReportAllocs()
	for b.Loop() {
		r := NewReader(bytes.NewReader(in))
		for r.Next() {
		}
	}
}

// Source is frozen: a method added to it breaks every adapter's decoder,
// so new capabilities go in optional interfaces instead (see its doc).
func TestSourceFrozen(t *testing.T) {
	var got []string
	for m := range reflect.TypeFor[Source]().Methods() {
		got = append(got, m.Name)
	}
	if want := []string{"Data", "Err", "Event", "Next"}; !slices.Equal(got, want) {
		t.Errorf("Source methods %v, want %v: add an optional interface instead", got, want)
	}
}

func TestReaderCommentsMidEvent(t *testing.T) {
	in := ": ping\n\ndata: a\n: mid-event, not a keepalive\ndata: b\n\n:\n\n"
	for _, comments := range []bool{false, true} {
		r := NewReader(strings.NewReader(in))
		r.Comments = comments
		var got []string
		for r.Next() {
			if r.Comment() {
				got = append(got, "keepalive")
				continue
			}
			got = append(got, string(r.Data()))
		}
		want := "a\nb"
		if comments {
			want = "keepalive,a\nb,keepalive"
		}
		if r.Err() != nil || strings.Join(got, ",") != want {
			t.Errorf("comments %v: %q %v", comments, got, r.Err())
		}
	}
}

// TestWriterRejectsNewlines: a newline in the name or data would end the
// line and start a second event, so nothing is written and ErrNewline is
// returned.
func TestWriterRejectsNewlines(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
	}{
		{"e", "a\nb"},
		{"e", "a\r\nb"},
		{"e", "a\rb"},
		{"a\nb", "ok"},
		{"a\rb", "ok"},
	} {
		var buf bytes.Buffer
		w := NewWriter(&buf)
		err := w.Event(tc.name, []byte(tc.data))
		if !errors.Is(err, ErrNewline) {
			t.Errorf("Event(%q, %q): got %v, want ErrNewline", tc.name, tc.data, err)
		}
		r := NewReader(&buf)
		if r.Next() {
			t.Errorf("Event(%q, %q) wrote an event: %q", tc.name, tc.data, buf.Bytes())
		}
		// The writer still works afterwards.
		if err := w.Event("e", []byte("ok")); err != nil {
			t.Fatal(err)
		}
	}
}
