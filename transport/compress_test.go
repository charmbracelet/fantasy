package transport

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// compressServer decodes gzip bodies unless the request header X-Refuse
// names a status to answer compressed bodies with.
func compressServer(t *testing.T, got *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		// SigV4 stand-in: the signature must cover the wire bytes and encoding.
		sum := sha256.Sum256(append([]byte(r.Header.Get("Content-Encoding")+"\n"), raw...))
		if r.Header.Get("X-Sig") != hex.EncodeToString(sum[:]) {
			t.Errorf("signature does not cover the sent bytes")
		}
		enc := r.Header.Get("Content-Encoding")
		*got = append(*got, enc)
		if enc != "" && r.Header.Get("X-Refuse") != "" {
			http.Error(w, "nope", map[string]int{"400": 400, "415": 415, "429": 429, "500": 500}[r.Header.Get("X-Refuse")])
			return
		}
		body := raw
		if enc == "gzip" {
			zr, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			body, _ = io.ReadAll(zr)
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func sigAuth() Authorizer {
	return AuthFunc(func(_ context.Context, req *http.Request, body []byte) error {
		sum := sha256.Sum256(append([]byte(req.Header.Get("Content-Encoding")+"\n"), body...))
		req.Header.Set("X-Sig", hex.EncodeToString(sum[:]))
		return nil
	})
}

func TestPostCompress(t *testing.T) {
	big := []byte(`{"messages":"` + strings.Repeat("hello world ", 1000) + `"}`)
	for _, tc := range []struct {
		name   string
		body   []byte
		header http.Header
		want   []string // Content-Encoding per attempt
		status int
	}{
		{"compressed", big, nil, []string{"gzip"}, 200},
		{"small stays plain", []byte(`{"a":1}`), nil, []string{""}, 200},
		{"400 falls back", big, http.Header{"X-Refuse": {"400"}}, []string{"gzip", ""}, 200},
		{"415 falls back", big, http.Header{"X-Refuse": {"415"}}, []string{"gzip", ""}, 200},
		{"429 is not a fallback", big, http.Header{"X-Refuse": {"429"}}, []string{"gzip"}, 429},
		{"500 is not a fallback", big, http.Header{"X-Refuse": {"500"}}, []string{"gzip"}, 500},
		{"caller encoding kept", big, http.Header{"Content-Encoding": {"identity"}}, []string{"identity"}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			srv := compressServer(t, &got)
			c := &Client{BaseURL: srv.URL, Auth: sigAuth(), Compress: new(Gzip)}
			resp, err := c.Post(t.Context(), "test", "/", tc.body, tc.header, nil)
			if tc.status == 200 {
				if err != nil {
					t.Fatal(err)
				}
				echo, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if !bytes.Equal(echo, tc.body) {
					t.Fatalf("server saw a different body")
				}
			} else if se, ok := err.(*StatusError); !ok || se.Status != tc.status {
				t.Fatalf("got %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("encodings %q, want %q", got, tc.want)
			}
		})
	}
}

// observer recompresses once after a rejection, like a dictionary
// compressor falling back from dcb to br.
type observer struct {
	Gzip
	calls, retries atomic.Int32
	retry          bool
}

func (o *observer) Compress(req *http.Request, body []byte) ([]byte, string, bool) {
	o.calls.Add(1)
	return o.Gzip.Compress(req, body)
}

func (o *observer) Observe(_ *http.Request, body []byte, resp *http.Response) bool {
	if len(body) == 0 {
		panic("observer must see the plain body")
	}
	if BodyRejected(resp.StatusCode) {
		o.retries.Add(1)
	}
	return o.retry
}

func TestPostObserver(t *testing.T) {
	big := bytes.Repeat([]byte("abcdefgh"), 512)
	for _, retry := range []bool{false, true} {
		var got []string
		srv := compressServer(t, &got)
		o := &observer{retry: retry}
		c := &Client{BaseURL: srv.URL, Auth: sigAuth(), Compress: o}
		resp, err := c.Post(t.Context(), "test", "/", big, http.Header{"X-Refuse": {"400"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		want := "gzip,"
		if retry {
			want = "gzip,gzip,"
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("retry=%v: encodings %q", retry, got)
		}
		if int(o.calls.Load()) != strings.Count(want, "gzip") {
			t.Fatalf("Compress called %d times", o.calls.Load())
		}
	}
}

func BenchmarkGzip(b *testing.B) {
	body := bytes.Repeat([]byte(`{"role":"tool","content":"func main() { fmt.Println(\"hi\") }"},`), 16<<10)
	var g Gzip
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		g.Compress(nil, body)
	}
}
