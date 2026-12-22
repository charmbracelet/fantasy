package sse

import (
	"errors"
	"strings"
	"testing"
)

// TestMaxEventLines: every line is held to MaxEvent, comments included,
// but only data lines count against what the event's data has used.
func TestMaxEventLines(t *testing.T) {
	const max = 100
	data := strings.Repeat("x", 80)
	for _, c := range []struct {
		name, in string
		comments bool
		events   int
		tooLarge bool
	}{
		{"long comment, skipped", ":" + strings.Repeat("c", max) + "\n\ndata: a\n\n", false, 0, true},
		{"long comment, reported", ":" + strings.Repeat("c", max) + "\n\ndata: a\n\n", true, 0, true},
		{"long comment inside an event", "data: a\n:" + strings.Repeat("c", max) + "\n\n", false, 0, true},
		{"comment at the limit", ":" + strings.Repeat("c", max-1) + "\n\ndata: a\n\n", false, 1, false},
		{"long id line", "id: " + strings.Repeat("i", max) + "\ndata: a\n\n", false, 0, true},
		{"id after data is not charged to it", "data: " + data + "\nid: " + strings.Repeat("i", 40) + "\n\n", false, 1, false},
		{"event after data is not charged to it", "data: " + data + "\nevent: " + strings.Repeat("e", 40) + "\n\n", false, 1, false},
		{"data lines add up", "data: " + data + "\ndata: " + data + "\n\n", false, 0, true},
	} {
		r := NewReader(strings.NewReader(c.in))
		r.MaxEvent, r.Comments = max, c.comments
		n := 0
		for r.Next() {
			n++
		}
		if n != c.events || errors.Is(r.Err(), ErrTooLarge) != c.tooLarge {
			t.Errorf("%s: %d events, err %v; want %d, too large %v", c.name, n, r.Err(), c.events, c.tooLarge)
		}
	}
}
