package sse

import (
	"errors"
	"strings"
	"testing"
)

// TestTooLarge: one oversized event, or one oversized line, is rejected
// instead of buffered without bound, and the reader stays stopped.
func TestTooLarge(t *testing.T) {
	const max = 1 << 10
	for name, in := range map[string]string{
		"one long data line":        "data: " + strings.Repeat("x", 4*max) + "\n\n",
		"many data lines":           strings.Repeat("data: "+strings.Repeat("y", 60)+"\n", 60) + "\n",
		"one huge line, no newline": "data: " + strings.Repeat("z", 4*max),
	} {
		r := NewReader(strings.NewReader(in))
		r.MaxEvent = max
		n := 0
		for r.Next() {
			n++
		}
		if !errors.Is(r.Err(), ErrTooLarge) {
			t.Errorf("%s: %d events, err %v, want ErrTooLarge", name, n, r.Err())
		}
		if r.Next() {
			t.Errorf("%s: Next returned true after ErrTooLarge", name)
		}
	}

	// An event just under the limit passes whole.
	ok := "data: " + strings.Repeat("a", max-16) + "\n\n" + "data: b\n\n"
	r := NewReader(strings.NewReader(ok))
	r.MaxEvent = max
	var got []string
	for r.Next() {
		got = append(got, string(r.Data()))
	}
	if r.Err() != nil || len(got) != 2 || len(got[0]) != max-16 || got[1] != "b" {
		t.Errorf("under the limit: %d events, err %v, first len %d", len(got), r.Err(), len(got[0]))
	}

	// The default allows large legitimate events.
	r = NewReader(strings.NewReader("data: " + strings.Repeat("q", 4<<20) + "\n\n"))
	if !r.Next() || len(r.Data()) != 4<<20 || r.Err() != nil {
		t.Errorf("4 MiB event under the default limit: err %v", r.Err())
	}
}
