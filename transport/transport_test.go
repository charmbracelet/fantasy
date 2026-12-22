package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

func TestPost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" || r.Header.Get("X-App") != "a" || r.URL.Path != "/v1/chat" {
			t.Errorf("bad request: %v %v", r.URL, r.Header)
		}
		if r.Header.Get("X-Fail") != "" {
			w.Header().Set("Retry-After", "2")
			w.Header().Set("X-Request-Id", "req_1")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"code":"rate_limit_exceeded"}}`))
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/v1/", Auth: Bearer("k")}

	resp, err := c.Post(t.Context(), "test", "/chat", []byte(`{}`), http.Header{"X-App": {"a"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	_, err = c.Post(t.Context(), "test", "/chat", []byte(`{}`), http.Header{"X-App": {"a"}, "X-Fail": {"1"}}, nil)
	se, ok := errors.AsType[*StatusError](err)
	if !ok {
		t.Fatalf("got %T %v", err, err)
	}
	fe := se.Classify("test", "rate_limit_exceeded", "")
	if fe.Kind != fantasy.ErrRateLimit || fe.Code != "rate_limit_exceeded" || fe.RetryAfter != 2*time.Second || fe.RequestID != "req_1" || !fe.Retryable() || fe.Message != "Too Many Requests" {
		t.Fatalf("%+v", fe)
	}
}

// TestTimeouts: an http.Client timeout is transient (worth retrying), a
// caller's deadline or cancellation is ErrCanceled, while connecting or
// while reading the body.
//
// Each outcome is the same whenever the timer fires (before the headers,
// in the body, or before the request is even sent), so the timers are a
// few milliseconds: nothing here depends on how long the server takes.
// TestPostSendsOnlyItsHeader: the header a caller prepared is the whole
// header. What Adapter.Prepare removed is not put back from Client.Header,
// and neither header is written to.
func TestPostSendsOnlyItsHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Kept") != "k" || r.Header.Get("X-App") != "" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("bad request header: %v", r.Header)
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Header: http.Header{"X-App": {"a"}}, Auth: Bearer("k")}
	h := http.Header{"X-Kept": {"k"}}
	resp, err := c.Post(t.Context(), "test", "/chat", []byte(`{}`), h, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(c.Header) != 1 || c.Header.Get("X-App") != "a" || len(h) != 1 {
		t.Errorf("Post changed a header it was given: client %v, call %v", c.Header, h)
	}
}

func TestBearerEmpty(t *testing.T) {
	if a := Bearer(""); a != nil {
		t.Errorf("Bearer(\"\") is %T, want nil", a)
	}
}

// TestTimeouts: an http.Client timeout is transient (worth retrying), a
// caller's deadline or cancellation is ErrCanceled, while connecting or
// while reading the body.
//
// Each outcome is the same whenever the timer fires (before the headers,
// in the body, or before the request is even sent), so the timers are a
// few milliseconds: nothing here depends on how long the server takes.
func TestTimeouts(t *testing.T) {
	stall := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/body" {
			w.Write([]byte("partial"))
			w.(http.Flusher).Flush()
		}
		select {
		case <-stall:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(stall) // before Close, which waits for the handlers
	read := func(t *testing.T, c *Client, ctx context.Context, path string) error {
		resp, err := c.Post(ctx, "test", path, []byte(`{}`), nil, nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		return NetError("test", err)
	}
	for _, path := range []string{"/headers", "/body"} {
		t.Run(path, func(t *testing.T) {
			hc := *srv.Client()
			hc.Timeout = 5 * time.Millisecond
			err := read(t, &Client{BaseURL: srv.URL, HTTP: &hc}, t.Context(), path)
			if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.Kind != fantasy.ErrTransient || fe.API != "test" {
				t.Errorf("client timeout: got %v, want transient", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
			defer cancel()
			if err := read(t, &Client{BaseURL: srv.URL, HTTP: srv.Client()}, ctx, path); fantasy.KindOf(err) != fantasy.ErrCanceled {
				t.Errorf("caller deadline: got %v, want canceled", err)
			}
			ctx, cancel = context.WithCancel(t.Context())
			time.AfterFunc(5*time.Millisecond, cancel)
			if err := read(t, &Client{BaseURL: srv.URL, HTTP: srv.Client()}, ctx, path); fantasy.KindOf(err) != fantasy.ErrCanceled {
				t.Errorf("caller cancel: got %v, want canceled", err)
			}
		})
	}
}

func TestNetError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want fantasy.ErrorKind
	}{
		{context.Canceled, fantasy.ErrCanceled},
		{&url.Error{Op: "Post", Err: context.DeadlineExceeded}, fantasy.ErrCanceled},
		{fmt.Errorf("read: %w", context.DeadlineExceeded), fantasy.ErrCanceled},
		{&url.Error{Op: "Post", Err: timeoutErr{}}, fantasy.ErrTransient},
		{io.ErrUnexpectedEOF, fantasy.ErrTransient},
	} {
		if got := NetError("test", tc.err).Kind; got != tc.want {
			t.Errorf("%v: got %v want %v", tc.err, got, tc.want)
		}
	}
}

// timeoutErr is shaped like net/http's client timeout error.
type timeoutErr struct{}

func (timeoutErr) Error() string        { return "Client.Timeout exceeded" }
func (timeoutErr) Timeout() bool        { return true }
func (timeoutErr) Is(target error) bool { return target == context.DeadlineExceeded }

func TestRequestID(t *testing.T) {
	for h, want := range map[string]string{"X-Request-Id": "a", "Request-Id": "b", "X-Amzn-Requestid": "c", "Apim-Request-Id": "d", "Cf-Ray": "e", "X-Other": ""} {
		if got := RequestID(http.Header{h: {want}}); got != want {
			t.Errorf("%s: got %q", h, got)
		}
	}
	if got := RequestID(http.Header{"Cf-Ray": {"ray"}, "X-Request-Id": {"req"}}); got != "req" {
		t.Errorf("the request id should win over the ray id, got %q", got)
	}
}

func TestPostCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := (&Client{BaseURL: "http://127.0.0.1:1"}).Post(ctx, "test", "/", nil, nil, nil)
	if fantasy.KindOf(err) != fantasy.ErrCanceled {
		t.Fatalf("got %v", err)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		h    http.Header
		want time.Duration
	}{
		{http.Header{"Retry-After-Ms": {"1500"}}, 1500 * time.Millisecond},
		{http.Header{"Retry-After": {"3"}}, 3 * time.Second},
		{http.Header{"Retry-After": {now.Add(5 * time.Second).Format(http.TimeFormat)}}, 5 * time.Second},
		{http.Header{"Retry-After": {"soon"}}, 0},
		{http.Header{}, 0},
	} {
		if got := retryAfter(tc.h, now); got != tc.want {
			t.Errorf("%v: got %v want %v", tc.h, got, tc.want)
		}
	}
}

// TestPostRejectsTarget: an empty or relative BaseURL, one that is not
// http or https, one with a query or fragment, and a path that is empty or
// lacks its leading "/" are ErrInvalidRequest, sent nowhere, and release
// the body; before the check they were ErrTransient, so callers retried
// them, or reached a mangled host. A query on the BaseURL used to be sent:
// "https://example.com/v1?api-version=1" + "/x" posted to
// "/v1?api-version=1/x".
func TestPostRejectsTarget(t *testing.T) {
	called := false
	c := &Client{HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return nil, errors.New("unreachable")
	})}}
	for _, tc := range []struct{ name, base, path, problem string }{
		{"empty base", "", "/chat", ""},
		{"no scheme", "api.openai.com/v1", "/chat", ""},
		{"host only", "localhost:8080/v1", "/chat", ""},
		{"scheme only", "https://", "/chat", ""},
		{"ftp", "ftp://example.com/v1", "/chat", ""},
		{"other scheme", "c:\\models", "/chat", ""},
		{"query in base", "https://example.com/v1?api-version=1", "/x", "query"},
		{"empty query", "https://example.com/v1?", "/x", "query"},
		{"fragment in base", "https://example.com/v1#anchor", "/x", "fragment"},
		{"empty fragment", "https://example.com/v1#", "/x", "fragment"},
		{"query before path", "https://example.com/v1/?x=1", "/chat/completions", "query"},
		{"empty path", "http://127.0.0.1:1/v1", "", ""},
		{"relative path", "http://127.0.0.1:1/v1", "chat/completions", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c.BaseURL = tc.base
			released := false
			_, err := c.Post(t.Context(), "test", tc.path, []byte(`{}`), nil, func() { released = true })
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.API != "test" || fe.Message == "" {
				t.Fatalf("got %#v, want ErrInvalidRequest", err)
			}
			if tc.problem != "" && !strings.Contains(fe.Message, tc.problem) {
				t.Errorf("message %q does not name the %s", fe.Message, tc.problem)
			}
			if !released {
				t.Error("release was not called")
			}
		})
	}
	if called {
		t.Error("an invalid target reached the HTTP client")
	}
	// What the check accepts still reaches the server.
	c.BaseURL = "http://127.0.0.1:1/v1/"
	_, err := c.Post(t.Context(), "test", "/chat", nil, nil, nil)
	if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.Kind != fantasy.ErrTransient {
		t.Fatalf("valid target: got %v, want a network error", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// chainMock is a stand-in compressor: it tags the body with "<enc>:" so
// the server can tell encodings apart and recover the plain body without
// a real codec.
type chainMock struct {
	enc   string
	min   int
	calls atomic.Int32
}

func (m *chainMock) Compress(_ *http.Request, body []byte) ([]byte, string, bool) {
	m.calls.Add(1)
	if len(body) < m.min {
		return nil, "", false
	}
	out := make([]byte, 0, len(body)+len(m.enc)+1)
	out = append(out, m.enc...)
	out = append(out, ':')
	out = append(out, body...)
	return out, m.enc, true
}

// chainObserver adds Observer to chainMock. retry is called on every
// response and decides whether to ask for one more compressed resend.
type chainObserver struct {
	chainMock
	observes atomic.Int32
	retry    func(*http.Response) bool
}

func (o *chainObserver) Observe(_ *http.Request, _ []byte, resp *http.Response) bool {
	o.observes.Add(1)
	return o.retry(resp)
}

// chainLog records the Content-Encoding of every request the server saw.
type chainLog struct {
	mu  sync.Mutex
	got []string
}

func (l *chainLog) encodings() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.got)
}

// chainServer answers a chainMock body: status decides by encoding and
// how many times that encoding was seen (1-based), 0 meaning accept and
// echo the plain body. It counts attempts per encoding too.
func chainServer(t *testing.T, log *chainLog, status func(enc string, n int) int) (*httptest.Server, func(enc string) int) {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := r.Header.Get("Content-Encoding")
		mu.Lock()
		seen[enc]++
		n := seen[enc]
		mu.Unlock()
		log.mu.Lock()
		log.got = append(log.got, enc)
		log.mu.Unlock()
		raw, _ := io.ReadAll(r.Body)
		if code := status(enc, n); code != 0 {
			http.Error(w, "refused", code)
			return
		}
		if enc != "" {
			prefix := []byte(enc + ":")
			if !bytes.HasPrefix(raw, prefix) {
				t.Errorf("body for %q lacks its tag: %q", enc, raw)
				return
			}
			raw = raw[len(prefix):]
		}
		w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	count := func(enc string) int {
		mu.Lock()
		defer mu.Unlock()
		return seen[enc]
	}
	return srv, count
}

func TestChainConstruction(t *testing.T) {
	a, b := &chainMock{enc: "a"}, &chainMock{enc: "b"}
	if Chain() != nil || Chain(nil, nil) != nil {
		t.Fatal("empty Chain should be nil")
	}
	if Chain(a) != Compressor(a) || Chain(nil, a, nil) != Compressor(a) {
		t.Fatal("single non-nil Chain should return it directly")
	}
	nested := Chain(Chain(a, b), nil, a)
	if nested == nil || nested == Compressor(a) {
		t.Fatal("multi-member Chain should be a chain")
	}
	body := []byte("hello")
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	// Direct Compress uses the first member that accepts the body.
	out, enc, ok := nested.Compress(req, body)
	if !ok || enc != "a" || string(out) != "a:hello" {
		t.Fatalf("Compress = %q %q %v", out, enc, ok)
	}
	// A member below its threshold declines and the next one encodes.
	skip := &chainMock{enc: "skip", min: 100}
	fallback := Chain(skip, b)
	out, enc, ok = fallback.Compress(req, body)
	if !ok || enc != "b" || string(out) != "b:hello" {
		t.Fatalf("fallback Compress = %q %q %v", out, enc, ok)
	}
	// None accepting means send plain.
	none := Chain(&chainMock{enc: "x", min: 100}, &chainMock{enc: "y", min: 100})
	if out, enc, ok := none.Compress(req, body); ok || out != nil || enc != "" {
		t.Fatalf("all declined: %q %q %v", out, enc, ok)
	}
}

func TestPostChainFallback(t *testing.T) {
	body := bytes.Repeat([]byte("abcdefgh"), 64)
	for _, tc := range []struct {
		name   string
		chain  func() (Compressor, *chainMock, *chainMock) // compressors for call-count checks
		status func(enc string, n int) int
		want   []string
		code   int // expected StatusError status; 0 means success
	}{
		{
			name: "415 falls back to next member",
			chain: func() (Compressor, *chainMock, *chainMock) {
				br, gz := &chainMock{enc: "br"}, &chainMock{enc: "gzip"}
				return Chain(br, gz), br, gz
			},
			status: func(enc string, _ int) int {
				if enc == "br" {
					return 415
				}
				return 0
			},
			want: []string{"br", "gzip"},
		},
		{
			name: "415 through chain to plain",
			chain: func() (Compressor, *chainMock, *chainMock) {
				br, gz := &chainMock{enc: "br"}, &chainMock{enc: "gzip"}
				return Chain(br, gz), br, gz
			},
			status: func(enc string, _ int) int {
				if enc != "" {
					return 415
				}
				return 0
			},
			want: []string{"br", "gzip", ""},
		},
		{
			name: "declining first member uses next",
			chain: func() (Compressor, *chainMock, *chainMock) {
				first, gz := &chainMock{enc: "br", min: len(body) + 1}, &chainMock{enc: "gzip"}
				return Chain(first, gz), first, gz
			},
			status: func(enc string, _ int) int { return 0 },
			want:   []string{"gzip"},
		},
		{
			name: "nested chain order",
			chain: func() (Compressor, *chainMock, *chainMock) {
				br, gz := &chainMock{enc: "br"}, &chainMock{enc: "gzip"}
				return Chain(Chain(br, &chainMock{enc: "zstd"}), gz), br, gz
			},
			status: func(enc string, _ int) int {
				if enc != "" {
					return 415
				}
				return 0
			},
			want: []string{"br", "zstd", "gzip", ""},
		},
		{
			name: "persistent 415 is bounded",
			chain: func() (Compressor, *chainMock, *chainMock) {
				br, gz := &chainMock{enc: "br"}, &chainMock{enc: "gzip"}
				return Chain(br, &chainMock{enc: "zstd"}, gz), br, gz
			},
			status: func(string, int) int { return 415 },
			want:   []string{"br", "zstd", "gzip", ""},
			code:   415,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			comp, a, b := tc.chain()
			log := &chainLog{}
			srv, count := chainServer(t, log, tc.status)
			c := &Client{BaseURL: srv.URL, Compress: comp}
			resp, err := c.Post(t.Context(), "test", "/", body, nil, nil)
			if tc.code == 0 {
				if err != nil {
					t.Fatal(err)
				}
				echo, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if !bytes.Equal(echo, body) {
					t.Fatalf("server saw a different body")
				}
			} else if se, ok := err.(*StatusError); !ok || se.Status != tc.code {
				t.Fatalf("got %v", err)
			}
			if got := log.encodings(); !slices.Equal(got, tc.want) {
				t.Fatalf("encodings %q, want %q", got, tc.want)
			}
			total := 0
			for _, enc := range tc.want {
				total += count(enc)
			}
			if a.calls.Load()+b.calls.Load() > 10 || total != len(tc.want) {
				t.Fatalf("attempts %d, Compress calls %d/%d", total, a.calls.Load(), b.calls.Load())
			}
		})
	}
}

// An Observer member still gets its one resend on a 400 (a dictionary
// miss) before the chain advances, and advancing falls to the next member
// on a 415 rather than straight to plain.
func TestPostChainObserver(t *testing.T) {
	body := bytes.Repeat([]byte("abcdefgh"), 64)

	// 400 dictionary miss: recompress with the same member and succeed.
	var retried atomic.Bool
	obs := &chainObserver{chainMock: chainMock{enc: "dcb"}, retry: func(resp *http.Response) bool {
		return resp.StatusCode == http.StatusBadRequest && retried.CompareAndSwap(false, true)
	}}
	gz := &chainMock{enc: "gzip"}
	log := &chainLog{}
	srv, _ := chainServer(t, log, func(enc string, n int) int {
		if enc == "dcb" && n == 1 {
			return 400
		}
		return 0
	})
	c := &Client{BaseURL: srv.URL, Compress: Chain(obs, gz)}
	resp, err := c.Post(t.Context(), "test", "/", body, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	echo, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(echo, body) {
		t.Fatal("server saw a different body")
	}
	if got, want := log.encodings(), []string{"dcb", "dcb"}; !slices.Equal(got, want) {
		t.Fatalf("encodings %q, want %q", got, want)
	}
	if obs.calls.Load() != 2 || gz.calls.Load() != 0 {
		t.Fatalf("Compress calls dcb=%d gzip=%d", obs.calls.Load(), gz.calls.Load())
	}

	// Observer retry is spent, then a 415 advances to the next member.
	retried.Store(false)
	obs = &chainObserver{chainMock: chainMock{enc: "dcb"}, retry: func(resp *http.Response) bool {
		return resp.StatusCode == http.StatusBadRequest && retried.CompareAndSwap(false, true)
	}}
	gz = &chainMock{enc: "gzip"}
	log = &chainLog{}
	srv, _ = chainServer(t, log, func(enc string, n int) int {
		switch {
		case enc == "dcb" && n == 1:
			return 400
		case enc == "dcb":
			return 415
		}
		return 0
	})
	c = &Client{BaseURL: srv.URL, Compress: Chain(obs, gz)}
	resp, err = c.Post(t.Context(), "test", "/", body, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got, want := log.encodings(), []string{"dcb", "dcb", "gzip"}; !slices.Equal(got, want) {
		t.Fatalf("encodings %q, want %q", got, want)
	}
	if obs.calls.Load() != 2 || gz.calls.Load() != 1 {
		t.Fatalf("Compress calls dcb=%d gzip=%d", obs.calls.Load(), gz.calls.Load())
	}

	// An Observer later in the chain still gets its one resend after an
	// earlier member was rejected with 415.
	retried.Store(false)
	br := &chainMock{enc: "br"}
	obs = &chainObserver{chainMock: chainMock{enc: "dcb"}, retry: func(resp *http.Response) bool {
		return resp.StatusCode == http.StatusBadRequest && retried.CompareAndSwap(false, true)
	}}
	log = &chainLog{}
	srv, _ = chainServer(t, log, func(enc string, n int) int {
		switch {
		case enc == "br":
			return 415
		case enc == "dcb" && n == 1:
			return 400
		}
		return 0
	})
	c = &Client{BaseURL: srv.URL, Compress: Chain(br, obs)}
	resp, err = c.Post(t.Context(), "test", "/", body, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got, want := log.encodings(), []string{"br", "dcb", "dcb"}; !slices.Equal(got, want) {
		t.Fatalf("encodings %q, want %q", got, want)
	}
	if br.calls.Load() != 1 || obs.calls.Load() != 2 {
		t.Fatalf("Compress calls br=%d dcb=%d", br.calls.Load(), obs.calls.Load())
	}

	// A persistent 415 with an Observer that always asks for a resend is
	// still bounded: one resend, the next member, then plain.
	obs = &chainObserver{chainMock: chainMock{enc: "dcb"}, retry: func(*http.Response) bool { return true }}
	gz = &chainMock{enc: "gzip"}
	log = &chainLog{}
	srv, _ = chainServer(t, log, func(string, int) int { return 415 })
	c = &Client{BaseURL: srv.URL, Compress: Chain(obs, gz)}
	_, err = c.Post(t.Context(), "test", "/", body, nil, nil)
	if se, ok := err.(*StatusError); !ok || se.Status != 415 {
		t.Fatalf("got %v", err)
	}
	if got, want := log.encodings(), []string{"dcb", "dcb", "gzip", ""}; !slices.Equal(got, want) {
		t.Fatalf("encodings %q, want %q", got, want)
	}
	if obs.calls.Load() != 2 || gz.calls.Load() != 1 {
		t.Fatalf("Compress calls dcb=%d gzip=%d", obs.calls.Load(), gz.calls.Load())
	}
}
