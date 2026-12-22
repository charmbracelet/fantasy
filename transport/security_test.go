package transport

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// TestPostURLErrorDoesNotLeakPassword: a URL that net/http refuses (here
// a newline in the path) must not return an error printing the URL's
// userinfo password.
func TestPostURLErrorDoesNotLeakPassword(t *testing.T) {
	c := &Client{BaseURL: "https://user:secretpass@proxy/v1"}
	_, err := c.Post(t.Context(), "test", "/\n", []byte(`{}`), nil, nil)
	if err == nil {
		t.Fatal("invalid URL was accepted")
	}
	if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.API != "test" || fe.Message == "" {
		t.Fatalf("got %#v, want ErrInvalidRequest with a message", err)
	}
	if bytes.Contains([]byte(err.Error()), []byte("secretpass")) {
		t.Fatalf("error leaks the URL password: %v", err)
	}
}

// TestRetryAfterClamps: huge, infinite and NaN Retry-After values are
// clamped before the float-to-Duration conversion can overflow.
func TestRetryAfterClamps(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		h    http.Header
		want time.Duration
	}{
		{"huge seconds", http.Header{"Retry-After": {"1e30"}}, 24 * time.Hour},
		{"max float seconds", http.Header{"Retry-After": {"1e308"}}, 24 * time.Hour},
		{"positive inf", http.Header{"Retry-After": {"Inf"}}, 24 * time.Hour},
		{"positive inf sign", http.Header{"Retry-After": {"+Inf"}}, 24 * time.Hour},
		{"nan", http.Header{"Retry-After": {"NaN"}}, 0},
		{"huge ms", http.Header{"Retry-After-Ms": {"1e30"}}, 24 * time.Hour},
		{"inf ms", http.Header{"Retry-After-Ms": {"Inf"}}, 24 * time.Hour},
		{"normal seconds", http.Header{"Retry-After": {"3"}}, 3 * time.Second},
		{"normal ms", http.Header{"Retry-After-Ms": {"1500"}}, 1500 * time.Millisecond},
		{"far date", http.Header{"Retry-After": {now.AddDate(100, 0, 0).Format(http.TimeFormat)}}, 24 * time.Hour},
		{"date", http.Header{"Retry-After": {now.Add(5 * time.Second).Format(http.TimeFormat)}}, 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := retryAfter(tc.h, now)
			if got != tc.want {
				t.Fatalf("retryAfter(%v) = %v, want %v", tc.h, got, tc.want)
			}
			if tc.want == 24*time.Hour {
				// Guard against the old conversion wrapping negative.
				if got <= 0 {
					t.Fatalf("overflowed to %v", got)
				}
			}
		})
	}
}

// TestPostChainDecliningFirstFallback: when the first chain member
// declines the body and a later member encodes it, a 415 advances past
// the member that actually encoded rather than resending the same coding.
func TestPostChainDecliningFirstFallback(t *testing.T) {
	body := bytes.Repeat([]byte("abcdefgh"), 64)
	for _, tc := range []struct {
		name string
		// build returns the chain and the compressors in order.
		build func() (Compressor, []*chainMock)
		want  []string
	}{
		{
			name: "two members, first declines",
			build: func() (Compressor, []*chainMock) {
				first, gz := &chainMock{enc: "br", min: len(body) + 1}, &chainMock{enc: "gzip"}
				return Chain(first, gz), []*chainMock{first, gz}
			},
			want: []string{"gzip", ""},
		},
		{
			name: "three members, first declines",
			build: func() (Compressor, []*chainMock) {
				first, br, gz := &chainMock{enc: "zstd", min: len(body) + 1}, &chainMock{enc: "br"}, &chainMock{enc: "gzip"}
				return Chain(first, br, gz), []*chainMock{first, br, gz}
			},
			want: []string{"br", "gzip", ""},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			comp, members := tc.build()
			log := &chainLog{}
			srv, _ := chainServer(t, log, func(enc string, _ int) int {
				if enc != "" {
					return http.StatusUnsupportedMediaType
				}
				return 0
			})
			c := &Client{BaseURL: srv.URL, Compress: comp}
			resp, err := c.Post(t.Context(), "test", "/", body, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			echo, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if !bytes.Equal(echo, body) {
				t.Fatal("server saw a different body")
			}
			if got := log.encodings(); !slices.Equal(got, tc.want) {
				t.Fatalf("encodings %q, want %q", got, tc.want)
			}
			// Each encoding is attempted once; the declining member is
			// only consulted while a chain attempt encodes.
			if members[0].calls.Load() != 1 {
				t.Fatalf("declining member Compress called %d times", members[0].calls.Load())
			}
			for i, m := range members[1:] {
				if m.calls.Load() != 1 {
					t.Fatalf("member %d Compress called %d times, want 1 (%s)", i+1, m.calls.Load(), fmt.Sprint(tc.want))
				}
			}
		})
	}
}
