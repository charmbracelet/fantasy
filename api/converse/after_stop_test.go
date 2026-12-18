package converse

import (
	"testing"

	"charm.land/fantasy/v2"
)

// TestEventAfterMessageStop pins the fuzz finding: content after messageStop
// must not reopen the finished message.
func TestEventAfterMessageStop(t *testing.T) {
	events := []StreamEvent{
		{Type: EventMessageStop, StopReason: "end_turn"},
		{Type: EventContentBlockDelta, Delta: BlockDelta{Text: "0"}},
	}
	s := &stream{}
	var got []fantasy.EventKind
	var err error
	for _, e := range events {
		if !s.handle(&e, func(ev fantasy.Event, e error) bool { got = append(got, ev.Kind); err = e; return true }) {
			break
		}
	}
	if s.err == nil {
		t.Fatalf("no error; events %v (%v)", got, err)
	}
	for _, k := range got {
		if k == fantasy.EventPartStart || k == fantasy.EventTextDelta {
			t.Fatalf("content after messageStop was emitted: %v", got)
		}
	}
}
