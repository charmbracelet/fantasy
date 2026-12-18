package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	c := &Client{BaseURL: srv.URL + "/v1/", Header: http.Header{"X-App": {"a"}}, Auth: Bearer("k")}

	resp, err := c.Post(t.Context(), "test", "/chat", []byte(`{}`), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	_, err = c.Post(t.Context(), "test", "/chat", []byte(`{}`), http.Header{"X-Fail": {"1"}}, nil)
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
			hc.Timeout = 50 * time.Millisecond
			err := read(t, &Client{BaseURL: srv.URL, HTTP: &hc}, t.Context(), path)
			if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.Kind != fantasy.ErrTransient || fe.API != "test" {
				t.Errorf("client timeout: got %v, want transient", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			if err := read(t, &Client{BaseURL: srv.URL, HTTP: srv.Client()}, ctx, path); fantasy.KindOf(err) != fantasy.ErrCanceled {
				t.Errorf("caller deadline: got %v, want canceled", err)
			}
			ctx, cancel = context.WithCancel(t.Context())
			time.AfterFunc(50*time.Millisecond, cancel)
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

// TestPostRejectsTarget: an empty or relative BaseURL, one that is not
// http or https, and a path that is empty or lacks its leading "/" are
// ErrInvalidRequest, sent nowhere, and release the body; before the check
// they were ErrTransient, so callers retried them, or reached a mangled
// host.
func TestPostRejectsTarget(t *testing.T) {
	called := false
	c := &Client{HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return nil, errors.New("unreachable")
	})}}
	for _, tc := range []struct{ name, base, path string }{
		{"empty base", "", "/chat"},
		{"no scheme", "api.openai.com/v1", "/chat"},
		{"host only", "localhost:8080/v1", "/chat"},
		{"scheme only", "https://", "/chat"},
		{"ftp", "ftp://example.com/v1", "/chat"},
		{"other scheme", "c:\\models", "/chat"},
		{"empty path", "http://127.0.0.1:1/v1", ""},
		{"relative path", "http://127.0.0.1:1/v1", "chat/completions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c.BaseURL = tc.base
			released := false
			_, err := c.Post(t.Context(), "test", tc.path, []byte(`{}`), nil, func() { released = true })
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.API != "test" || fe.Message == "" {
				t.Fatalf("got %#v, want ErrInvalidRequest", err)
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
