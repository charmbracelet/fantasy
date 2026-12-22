package transport

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type closeSpy struct {
	io.Reader
	closed atomic.Bool
}

func (s *closeSpy) Close() error {
	s.closed.Store(true)
	return nil
}

type panicObserver struct{}

func (panicObserver) Compress(*http.Request, []byte) ([]byte, string, bool) { return nil, "", false }
func (panicObserver) Observe(*http.Request, []byte, *http.Response) bool    { panic("observe") }

// TestPostObservePanicClosesBody: the caller never sees the response of a
// Post that panics, so Post closes its body.
func TestPostObservePanicClosesBody(t *testing.T) {
	body := &closeSpy{Reader: strings.NewReader("x")}
	c := Client{BaseURL: "http://example.invalid", Compress: panicObserver{}, HTTP: &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			r.Body.Close()
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: body, Request: r}, nil
		}),
	}}
	func() {
		defer func() {
			if v := recover(); v != "observe" {
				t.Errorf("recovered %v", v)
			}
		}()
		c.Post(t.Context(), "test", "/", []byte("{}"), nil, nil)
	}()
	if !body.closed.Load() {
		t.Error("response body not closed")
	}
}

// TestPostStalled415: a server that sends its 415 and holds the body open
// does not hold up the plain resend.
func TestPostStalled415(t *testing.T) {
	for _, proto := range []string{"h1", "h2"} {
		t.Run(proto, func(t *testing.T) {
			done := make(chan struct{})
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if r.Header.Get("Content-Encoding") == "" {
					return
				}
				w.WriteHeader(http.StatusUnsupportedMediaType)
				io.WriteString(w, "no")
				w.(http.Flusher).Flush()
				<-done
			}))
			if proto == "h2" {
				srv.EnableHTTP2 = true
				srv.StartTLS()
			} else {
				srv.Start()
			}
			defer srv.Close()
			defer close(done) // before srv.Close, which waits for the handler
			// Only bounds the failure: a stalled drain lasts until it.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			c := Client{BaseURL: srv.URL, HTTP: srv.Client(), Compress: new(Gzip)}
			start := time.Now()
			resp, err := c.Post(ctx, "test", "/", []byte(strings.Repeat("a", MinCompressSize*2)), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("resend took %v", d)
			}
		})
	}
}
