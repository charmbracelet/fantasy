package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// releaseCounter records release calls and checks the buffer is untouched
// until then; release scribbles over it like a pool reusing it.
type releaseCounter struct {
	n    atomic.Int32
	done chan struct{}
	buf  []byte
}

// newReleaseCounter also checks, when the test ends, that release was
// called exactly once. A second call has no deadline to be waited out, so
// that check runs at the end of the test, when every call the test caused
// has been made, and its outcome does not depend on timing.
func newReleaseCounter(t *testing.T, buf []byte) *releaseCounter {
	r := &releaseCounter{done: make(chan struct{}), buf: buf}
	t.Cleanup(func() {
		if n := r.n.Load(); n != 1 {
			t.Errorf("release called %d times", n)
		}
	})
	return r
}

func (r *releaseCounter) release() {
	if r.n.Add(1) == 1 {
		clear(r.buf)
		close(r.done)
	}
}

func (r *releaseCounter) wait(t *testing.T) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(5 * time.Second): // only bounds a hang
		t.Fatal("release never called")
	}
}

func TestPostRelease(t *testing.T) {
	big := []byte(`{"messages":"` + strings.Repeat("hello world ", 1000) + `"}`)
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/redirect":
			http.Redirect(w, r, srvURL+"/", http.StatusTemporaryRedirect)
		case r.Header.Get("Content-Encoding") != "" && r.Header.Get("X-Refuse") != "":
			w.WriteHeader(http.StatusUnsupportedMediaType)
		case r.Header.Get("X-Status") != "":
			w.WriteHeader(http.StatusInternalServerError)
		case r.Header.Get("Content-Encoding") == "" && !bytes.Equal(raw, big):
			w.WriteHeader(http.StatusTeapot) // caller's buffer reused too early
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	failAuth := AuthFunc(func(context.Context, *http.Request, []byte) error { return errors.New("no key") })
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		name   string
		client Client
		ctx    context.Context
		path   string
		header http.Header
		ok     bool
	}{
		{"plain", Client{BaseURL: srv.URL}, t.Context(), "/", nil, true},
		{"compressed", Client{BaseURL: srv.URL, Compress: new(Gzip)}, t.Context(), "/", nil, true},
		{"fallback resend", Client{BaseURL: srv.URL, Compress: new(Gzip)}, t.Context(), "/", http.Header{"X-Refuse": {"1"}}, true},
		{"redirect replays body", Client{BaseURL: srv.URL}, t.Context(), "/redirect", nil, true},
		{"status error", Client{BaseURL: srv.URL}, t.Context(), "/", http.Header{"X-Status": {"1"}}, false},
		{"auth error", Client{BaseURL: srv.URL, Auth: failAuth}, t.Context(), "/", nil, false},
		{"network error", Client{BaseURL: "http://127.0.0.1:1"}, t.Context(), "/", nil, false},
		{"canceled", Client{BaseURL: srv.URL}, canceled, "/", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := bytes.Clone(big)
			rc := newReleaseCounter(t, buf)
			resp, err := tc.client.Post(tc.ctx, "test", tc.path, buf, tc.header, rc.release)
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
			} else if err == nil {
				t.Fatal("want error")
			}
			rc.wait(t)
		})
	}
}

func TestPostReleaseOnAuthPanic(t *testing.T) {
	for _, compress := range []Compressor{nil, new(Gzip)} {
		buf := bytes.Repeat([]byte("x"), 4096)
		rc := newReleaseCounter(t, buf)
		c := &Client{BaseURL: "http://127.0.0.1:1", Compress: compress, Auth: AuthFunc(func(context.Context, *http.Request, []byte) error {
			panic("signer bug")
		})}
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("panic swallowed")
				}
			}()
			c.Post(t.Context(), "test", "/", buf, nil, rc.release)
		}()
		rc.wait(t)
	}
}

// lateReader answers before reading the body, then uploads it later, as
// net/http may when a server responds early. release must wait for it.
type lateReader struct {
	t        *testing.T
	want     []byte
	rc       *releaseCounter
	status   []int // per attempt
	attempts int
	read     chan struct{}
	// upload is closed by the test when the late upload may begin: after
	// it has checked that nothing was released while the upload was
	// still pending.
	upload chan struct{}
	wg     sync.WaitGroup
}

func (l *lateReader) RoundTrip(req *http.Request) (*http.Response, error) {
	status := l.status[l.attempts]
	l.attempts++
	plain := req.Header.Get("Content-Encoding") == ""
	if !plain {
		io.Copy(io.Discard, req.Body)
		req.Body.Close()
	} else {
		l.wg.Go(func() {
			select {
			case <-l.upload:
			case <-l.t.Context().Done(): // the test failed before starting it
				return
			}
			if l.rc.n.Load() != 0 {
				l.t.Error("released before the body was read")
			}
			got, _ := io.ReadAll(req.Body)
			if !bytes.Equal(got, l.want) {
				l.t.Error("body changed before it was read")
			}
			req.Body.Close()
			close(l.read)
		})
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
}

func TestPostReleaseAfterLateUpload(t *testing.T) {
	big := []byte(`{"messages":"` + strings.Repeat("hello world ", 1000) + `"}`)
	for _, tc := range []struct {
		name     string
		compress Compressor
		status   []int
	}{
		{"plain", nil, []int{200}},
		{"after 415 fallback", new(Gzip), []int{415, 200}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := bytes.Clone(big)
			rc := newReleaseCounter(t, buf)
			lr := &lateReader{t: t, want: big, rc: rc, status: tc.status, read: make(chan struct{}), upload: make(chan struct{})}
			// The upload goroutine reports with t, so it must be done
			// before the test is.
			t.Cleanup(lr.wg.Wait)
			c := &Client{BaseURL: "http://x", HTTP: &http.Client{Transport: lr}, Compress: tc.compress}
			resp, err := c.Post(t.Context(), "test", "/", buf, nil, rc.release)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if rc.n.Load() != 0 {
				t.Fatal("released while the upload was still pending")
			}
			close(lr.upload)
			<-lr.read
			rc.wait(t)
			if lr.attempts != len(tc.status) {
				t.Fatalf("%d attempts", lr.attempts)
			}
		})
	}
}
