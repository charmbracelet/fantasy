package converse

import "testing"

// TestSlowRejectsTrailing: the jsontext path must reject trailing data
// even when it starts with a byte that cannot begin a token (x, }, ~,
// NUL), which PeekKind alone reports as EOF.
func TestSlowRejectsTrailing(t *testing.T) {
	const base = `{"stopReason":"end_turn"}`
	for _, suffix := range []string{" x", "}", "~", "\x00", " {}", "null", " 1", "[DONE]"} {
		var x eventDecoder
		var e StreamEvent
		if err := x.decode(EventMessageStop, []byte(base+suffix), &e); err == nil {
			t.Errorf("slow path accepted trailing data %q", suffix)
		}
	}
	// Trailing whitespace alone is fine.
	var x eventDecoder
	var e StreamEvent
	if err := x.decode(EventMessageStop, []byte(base+"  \n"), &e); err != nil {
		t.Errorf("trailing whitespace rejected: %v", err)
	}
}
