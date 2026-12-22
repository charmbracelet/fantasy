package wire

import (
	"net/http"
	"testing"
)

// TestMergeHeader: later sources win per canonical key, and values are
// clipped so appending to the result never writes into a source.
func TestMergeHeader(t *testing.T) {
	shared := make([]string, 1, 4)
	shared[0] = "client"
	h := MergeHeader(http.Header{"Accept": {"default"}},
		http.Header{"x-a": shared, "x-b": {"client"}},
		http.Header{"X-B": {"request"}, "accept": {"request"}})
	h.Add("X-A", "added")
	if got := h.Values("X-A"); len(got) != 2 || got[0] != "client" || got[1] != "added" {
		t.Errorf("X-A = %q", got)
	}
	if shared[:2][1] != "" {
		t.Errorf("Add wrote into the source's array: %q", shared[:2])
	}
	if got := h.Values("X-B"); len(got) != 1 || got[0] != "request" {
		t.Errorf("X-B = %q, want the later source's", got)
	}
	if got := h.Values("Accept"); len(got) != 1 || got[0] != "request" {
		t.Errorf("Accept = %q, want the later source's", got)
	}
	if len(h) != 3 {
		t.Errorf("keys %v, want canonical Accept, X-A, X-B only", h)
	}
}
