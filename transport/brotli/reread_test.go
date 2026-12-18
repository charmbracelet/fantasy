package brotli

import (
	"testing"

	"charm.land/fantasy/v2/transport"
)

// TestRereadFileUnderDefaults: an agent that views a file it has already
// seen sends a delta that compresses to almost nothing against the
// previous body. That is the dictionary working, not a bomb, so the
// default guard must let it through.
func TestRereadFileUnderDefaults(t *testing.T) {
	var log wireLog
	srv := echoServer(t, &log, nil)
	c := &transport.Client{BaseURL: srv.URL, Compress: &DictCompressor{}}
	files := corpus(t, 2<<20)
	big := files[0]
	for _, f := range files {
		if len(f) > len(big) {
			big = f
		}
	}
	conv := newConversation("a", [][]byte{big})
	for i := range 12 {
		body := conv.step()
		post(t, c, body)
		r := log.last(1)[0]
		t.Logf("step %d: body %d KiB, wire %d B (%s), status %d", i, len(body)>>10, r.wire, r.encoding, r.status)
		if r.status != 200 {
			t.Fatalf("step %d: status %d re-reading a %d KiB file", i, r.status, len(big)>>10)
		}
	}
}
