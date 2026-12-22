package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
)

// HTTP/2 may close a request body while it is still reading it, which
// released the pooled buffer under the Read (run with -race).
func TestRefReaderCloseDuringRead(t *testing.T) {
	for range 200 {
		buf := bytes.Repeat([]byte("x"), 1<<16)
		ref := &bodyRef{release: func() { clear(buf) }} // the pool reusing it
		ref.n.Store(1)
		req := &http.Request{}
		setBody(req, buf, ref)
		ref.drop() // Post's own reference

		started := make(chan struct{})
		var once sync.Once
		var wg sync.WaitGroup
		wg.Go(func() {
			defer once.Do(func() { close(started) })
			p := make([]byte, 512)
			for {
				n, err := req.Body.Read(p)
				once.Do(func() { close(started) })
				if bytes.IndexByte(p[:n], 0) >= 0 {
					t.Error("read the buffer after its release")
					return
				}
				if err != nil {
					if err != io.EOF && err != io.ErrClosedPipe {
						t.Error(err)
					}
					return
				}
			}
		})
		<-started
		req.Body.Close()
		wg.Wait()
		if n, err := req.Body.Read(make([]byte, 1)); n != 0 || err != io.ErrClosedPipe {
			t.Fatalf("Read after Close = %d, %v", n, err)
		}
		if t.Failed() {
			return
		}
	}
}

// A request canceled while authorizing is not an authentication failure.
func TestCancelDuringAuthorize(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &Client{BaseURL: "http://127.0.0.1:1", Auth: AuthFunc(func(ctx context.Context, _ *http.Request, _ []byte) error {
		cancel()
		return ctx.Err()
	})}
	_, err := c.Post(ctx, "test", "/", []byte("{}"), nil, nil)
	if k := fantasy.KindOf(err); k != fantasy.ErrCanceled || !errors.Is(err, context.Canceled) {
		t.Fatalf("kind %v, err %v", k, err)
	}
}
