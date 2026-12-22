package wire

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

// TestDrainTrailerNeedsEOF: net/http fills the declared trailers only at
// the end of the body, so a drain that stops at its bound, or on a read
// error, has names without values to report: none.
func TestDrainTrailerNeedsEOF(t *testing.T) {
	for _, c := range []struct {
		name string
		size int
		want string
	}{
		{"empty", 0, "1"},
		{"at the bound", drainMax, "1"},
		{"past the bound", drainMax + 1, ""},
		{"far past it", 4 * drainMax, ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Trailer", "X-Cost")
			w.(http.Flusher).Flush()
			io.WriteString(w, strings.Repeat("x", c.size))
			w.Header().Set("X-Cost", "1")
		}))
		resp, err := srv.Client().Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		got := DrainTrailer(resp)
		resp.Body.Close()
		srv.Close()
		if got.Get("X-Cost") != c.want || (c.want == "") != (got == nil) {
			t.Errorf("%s: %v, want %q", c.name, got, c.want)
		}
	}
	resp := &http.Response{
		Body:    io.NopCloser(iotest.ErrReader(errors.New("reset"))),
		Trailer: http.Header{"X-Cost": nil},
	}
	if got := DrainTrailer(resp); got != nil {
		t.Errorf("read error: %v", got)
	}
}
