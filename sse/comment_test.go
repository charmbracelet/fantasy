package sse

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// TestWriterCommentRejectsNewlines: a newline in a comment would end it
// and let untrusted comment text inject a fake event frame, so Comment
// writes nothing and returns ErrNewline.
func TestWriterCommentRejectsNewlines(t *testing.T) {
	for _, text := range []string{"hi\nthere", "hi\rthere", "hi\r\nthere", "x\n\ndata: injected\n\n", "\n", "\r"} {
		var buf bytes.Buffer
		w := NewWriter(&buf)
		if err := w.Comment(text); !errors.Is(err, ErrNewline) {
			t.Errorf("Comment(%q) = %v, want ErrNewline", text, err)
		}
		if buf.Len() != 0 {
			t.Errorf("Comment(%q) wrote %q", text, buf.String())
		}
		if err := w.Comment("ok"); err != nil {
			t.Fatalf("writer unusable after rejected comment: %v", err)
		}
		if buf.String() != ": ok\n\n" {
			t.Fatalf("after rejected comment wrote %q", buf.String())
		}
	}

	// The rejected newline never becomes an event.
	var buf bytes.Buffer
	if err := NewWriter(&buf).Comment("keepalive\ndata: forged\n\n"); !errors.Is(err, ErrNewline) {
		t.Fatal(err)
	}
	r := NewReader(strings.NewReader(buf.String()))
	if r.Next() || r.Err() != nil {
		t.Fatalf("rejected comment produced an event: %q err %v", r.Data(), r.Err())
	}
}
