//go:build !race

package servercodec_test

import (
	"io"
	"net/http/httptest"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/servercodec"
)

// nopEncoder takes everything and writes nothing.
type nopEncoder struct{}

func (nopEncoder) Event(fantasy.Event) error { return nil }
func (nopEncoder) Fail(error) error          { return nil }

// TestWriteStreamDeltaAllocs: passing a delta on allocates nothing, so a
// long stream costs no more than a short one.
func TestWriteStreamDeltaAllocs(t *testing.T) {
	allocs := func(deltas int) float64 {
		stream := func(yield func(fantasy.Event, error) bool) {
			for range deltas {
				if !yield(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: "x"}, nil) {
					return
				}
			}
			yield(fantasy.Event{Kind: fantasy.EventFinish}, nil)
		}
		w := httptest.NewRecorder()
		return testing.AllocsPerRun(100, func() {
			if _, err := servercodec.WriteStream(w, servercodec.ContentTypeSSE, stream, func(io.Writer) servercodec.Encoder { return nopEncoder{} }, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
	if short, long := allocs(1), allocs(1001); long != short {
		t.Errorf("%.0f allocs for 1 delta, %.0f for 1001", short, long)
	}
}
