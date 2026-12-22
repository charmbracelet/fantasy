package modelcatalog

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"charm.land/catwalk/v3/pkg/catwalk"
	"charm.land/fantasy/v2/transport"
)

// reverseCompressor is a caller's compressor: it reverses the body under an
// encoding no built-in here knows, so a round trip through the server can
// only succeed if this exact compressor was installed and applied.
type reverseCompressor struct {
	enc   string
	calls atomic.Int32
}

func (c *reverseCompressor) Compress(_ *http.Request, body []byte) ([]byte, string, bool) {
	c.calls.Add(1)
	out := slices.Clone(body)
	slices.Reverse(out)
	return out, c.enc, true
}

// compressServer echoes the decoded body back and reports the encoding it
// saw on each request, so a test proves the client really encoded the body
// rather than only that a field is set.
func compressServer(t *testing.T) (*httptest.Server, <-chan string) {
	t.Helper()
	seen := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read: "+err.Error(), http.StatusBadRequest)
			return
		}
		enc := r.Header.Get("Content-Encoding")
		body := raw
		switch enc {
		case "gzip":
			zr, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				http.Error(w, "not gzip: "+err.Error(), http.StatusBadRequest)
				return
			}
			body, _ = io.ReadAll(zr)
		case "x-reverse":
			body = slices.Clone(raw)
			slices.Reverse(body)
		}
		seen <- enc
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

// roundTrip posts body and checks the server decoded it back to body.
func roundTrip(t *testing.T, c *transport.Client, body []byte, seen <-chan string) string {
	t.Helper()
	resp, err := c.Post(t.Context(), "test", "/", body, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	echo, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(echo, body) {
		t.Fatalf("server decoded %q, want %q", echo, body)
	}
	select {
	case enc := <-seen:
		return enc
	default:
		t.Fatal("server saw no request")
		return ""
	}
}

func TestEncoding(t *testing.T) {
	for _, tc := range []struct {
		enc    catwalk.RequestEncoding
		want   string
		wantOK bool
	}{
		{"", "", false},
		{catwalk.RequestEncodingNone, "", false},
		{catwalk.RequestEncodingGzip, "gzip", true},
		{catwalk.RequestEncodingBrotli, "brotli", true},
		{"zstd", "zstd", true},
	} {
		got, ok := Encoding(catwalk.Provider{ID: "p", RequestEncoding: tc.enc})
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("Encoding(%q) = %q, %v; want %q, %v", tc.enc, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestSetCompress(t *testing.T) {
	big := []byte(`{"messages":"` + strings.Repeat("hello world ", 200) + `"}`)
	prov := func(enc catwalk.RequestEncoding) catwalk.Provider {
		return catwalk.Provider{ID: "test-provider", RequestEncoding: enc}
	}
	for _, tc := range []struct {
		name string
		enc  catwalk.RequestEncoding
		// pre is a compressor already on the client; custom is what the
		// caller passes to SetCompress; rev, when set, is the caller
		// compressor that custom carries.
		pre     transport.Compressor
		rev     *reverseCompressor
		custom  map[string]transport.Compressor
		body    []byte
		wantErr string
		// wantEnc is the Content-Encoding the server must see, and
		// wantCalls the count on the caller compressor.
		wantEnc   string
		wantCalls int32
	}{
		{name: "unset clears a stale compressor", enc: "", pre: &reverseCompressor{enc: "x-reverse"}, body: big, wantEnc: ""},
		{name: "none clears a stale compressor", enc: catwalk.RequestEncodingNone, pre: &reverseCompressor{enc: "x-reverse"}, body: big, wantEnc: ""},
		{name: "gzip uses the core compressor", enc: catwalk.RequestEncodingGzip, body: big, wantEnc: "gzip"},
		{name: "gzip leaves a short body plain", enc: catwalk.RequestEncodingGzip, body: []byte(`{"a":1}`), wantEnc: ""},
		{name: "brotli uses the caller compressor", enc: catwalk.RequestEncodingBrotli, rev: &reverseCompressor{enc: "x-reverse"}, body: big, wantEnc: "x-reverse", wantCalls: 1},
		// A compressor left from another provider would encode for the wrong one, so an error clears it.
		{name: "brotli without a compressor is an error and clears a stale compressor", enc: catwalk.RequestEncodingBrotli, pre: &reverseCompressor{enc: "x-reverse"}, body: big, wantErr: "brotli", wantEnc: ""},
		{name: "nil custom entry is no compressor", enc: catwalk.RequestEncodingBrotli, custom: map[string]transport.Compressor{"brotli": nil}, body: big, wantErr: "brotli", wantEnc: ""},
		{name: "custom wins over built-in gzip", enc: catwalk.RequestEncodingGzip, rev: &reverseCompressor{enc: "x-reverse"}, body: big, wantEnc: "x-reverse", wantCalls: 1},
		{name: "unknown encoding needs a caller compressor", enc: "zstd", body: big, wantErr: "zstd", wantEnc: ""},
		{name: "unknown encoding with a caller compressor", enc: "zstd", rev: &reverseCompressor{enc: "x-reverse"}, body: big, wantEnc: "x-reverse", wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := compressServer(t)
			c := &transport.Client{BaseURL: srv.URL, Compress: tc.pre}
			custom := tc.custom
			if tc.rev != nil {
				custom = map[string]transport.Compressor{string(tc.enc): tc.rev}
			}
			err := SetCompress(prov(tc.enc), c, custom)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("SetCompress: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("SetCompress error = %v, want it to name %q", err, tc.wantErr)
			}
			if got := roundTrip(t, c, tc.body, seen); got != tc.wantEnc {
				t.Fatalf("server saw Content-Encoding %q, want %q", got, tc.wantEnc)
			}
			if tc.rev != nil && tc.rev.calls.Load() != tc.wantCalls {
				t.Fatalf("caller compressor called %d times, want %d", tc.rev.calls.Load(), tc.wantCalls)
			}
		})
	}
}

// A provider with no encoding and a nil client is a no-op, not a panic; a
// provider with an encoding there is a caller bug worth reporting.
func TestSetCompressNilClient(t *testing.T) {
	if err := SetCompress(catwalk.Provider{ID: "p"}, nil, nil); err != nil {
		t.Errorf("no encoding on a nil client: %v", err)
	}
	err := SetCompress(catwalk.Provider{ID: "p", RequestEncoding: catwalk.RequestEncodingGzip}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "nil") {
		t.Errorf("gzip on a nil client: %v, want an error about a nil client", err)
	}
}

// A client shared across providers must not keep gzipping for one that
// declares no encoding.
func TestSetCompressSwitchToPlainProvider(t *testing.T) {
	big := []byte(`{"messages":"` + strings.Repeat("hello world ", 200) + `"}`)
	srv, seen := compressServer(t)
	c := &transport.Client{BaseURL: srv.URL}
	if err := SetCompress(catwalk.Provider{ID: "zipped", RequestEncoding: catwalk.RequestEncodingGzip}, c, nil); err != nil {
		t.Fatal(err)
	}
	if got := roundTrip(t, c, big, seen); got != "gzip" {
		t.Fatalf("Content-Encoding %q, want gzip", got)
	}
	if err := SetCompress(catwalk.Provider{ID: "plain"}, c, nil); err != nil {
		t.Fatal(err)
	}
	if c.Compress != nil {
		t.Errorf("compressor left on the client: %T", c.Compress)
	}
	if got := roundTrip(t, c, big, seen); got != "" {
		t.Fatalf("plain provider got Content-Encoding %q", got)
	}
}
