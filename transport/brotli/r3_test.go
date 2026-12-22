package brotli

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	brrr "github.com/molecule-man/go-brrr"
)

// An over-long byte sequence overran the 32-byte hash and panicked, on the
// client (Dictionary-Stored) and on both server paths. 44 characters
// without padding decode to 33 bytes, so the length alone is not enough.
func TestOverlongSFHash(t *testing.T) {
	plain := []byte(strings.Repeat(`{"a":"hello"}`, 200))
	compressed, err := brrr.Compress(plain, level)
	if err != nil {
		t.Fatal(err)
	}
	srv := DecodeRequests(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a malformed field reached the handler")
	}), NewMemoryStore(1<<20, 0), Options{Scope: testScope})
	serve := func(enc, header, value string, body []byte) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		r.Header.Set("Content-Encoding", enc)
		r.Header.Set(header, value)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s %s: status %d", enc, header, w.Code)
		}
	}
	for _, n := range []int{44, 64, 4096} {
		bad := ":" + strings.Repeat("A", n) + ":"
		if _, _, err := parseSFHash(bad); err == nil {
			t.Errorf("parseSFHash accepted %d characters", n)
		}

		sum := sha256.Sum256(plain)
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set(HeaderDigest, "sha-256="+sfBytes(sum[:]))
		c := &DictCompressor{}
		if c.Observe(req, plain, &http.Response{StatusCode: 200, Header: http.Header{HeaderStored: {bad}}}) {
			t.Error("Observe asked for a resend")
		}
		if held, _ := c.Held(); held != 0 {
			t.Error("Observe remembered a body on a malformed acknowledgment")
		}

		dcb := append([]byte(dcbMagic), make([]byte, sha256.Size)...)
		serve("dcb", HeaderAvailable, bad, dcb)
		serve("br", HeaderDigest, "sha-256="+bad, compressed)
	}
}

// Content-Encoding split over several header lines was read as its first
// line alone.
func TestMultiLineContentEncoding(t *testing.T) {
	plain := []byte(strings.Repeat(`{"a":"hello"}`, 200))
	compressed, err := brrr.Compress(plain, level)
	if err != nil {
		t.Fatal(err)
	}
	type seen struct {
		status int
		values []string
		body   string
	}
	serve := func(lines []string) (got seen) {
		h := DecodeRequests(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			got.values, got.body = slices.Clone(r.Header.Values("Content-Encoding")), string(b)
		}), nil, Options{})
		r := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(compressed))
		r.Header["Content-Encoding"] = slices.Clone(lines)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		got.status = w.Code
		return got
	}
	for _, lines := range [][]string{{"br", "gzip"}, {"identity", "br"}} {
		joined := strings.Join(lines, ", ")
		one, many := serve([]string{joined}), serve(lines)
		if one.status != many.status || !slices.Equal(one.values, many.values) || one.body != many.body {
			t.Errorf("%q: one line gave %d %q (%d bytes), several gave %d %q (%d bytes)",
				joined, one.status, one.values, len(one.body), many.status, many.values, len(many.body))
		}
	}
}
