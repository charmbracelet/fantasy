package cachetest

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// capture records each request body and fails the call, so a test sees
// exactly the bytes a client posts.
type capture struct{ bodies [][]byte }

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		return nil, err
	}
	c.bodies = append(c.bodies, b)
	return &http.Response{
		StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{}`)), Request: r,
	}, nil
}

// Session checks a client end to end over a growing agent session (the
// benchfixture conversation, one tool turn per step, with a cache hint
// that moves to the newest message as apps place it): with an
// EncodeCache for the client, every request posts the body it posts
// without one.
func Session(t *testing.T, model string, newClient func(*http.Client) fantasy.Model) {
	t.Helper()
	cp := &capture{}
	m := newClient(&http.Client{Transport: cp})
	ec := fantasy.NewEncodeCache(m)
	if ec == nil {
		t.Fatalf("%T cannot use an EncodeCache", m)
	}
	send := func(req *fantasy.Request) []byte {
		n := len(cp.bodies)
		for range m.Stream(context.Background(), req) { //nolint:errcheck // only the request sent matters
		}
		if len(cp.bodies) != n+1 {
			t.Fatalf("%d requests posted, want 1", len(cp.bodies)-n)
		}
		return cp.bodies[n]
	}
	for i, req := range SessionRequests(model, 12) {
		want := send(req)
		cached := req.Clone()
		cached.EncodeCache = ec
		if got := send(cached); !bytes.Equal(got, want) {
			t.Fatalf("step %d: cached body differs:\n got %.1000s\nwant %.1000s", i, got, want)
		}
	}
}

// SessionRequests returns the requests of a growing agent session of n
// tool turns: one history whose strings every step shares, as an agent's
// does, with a cache hint on the newest message, which apps move there
// every step.
func SessionRequests(model string, n int) []*fantasy.Request {
	conv := bf.Base()
	reqs := make([]*fantasy.Request, n)
	for i := range n {
		conv.AddStep("Let me read the next file.", bf.StepCall(i), bf.FileBody(i))
		req := bf.Request(conv)
		req.Model = model
		last := &req.Messages[len(req.Messages)-1]
		last.Parts[0].Cache = &fantasy.CacheHint{}
		reqs[i] = req
	}
	return reqs
}

// Held returns the heap bytes an EncodeCache for m still holds
// after run has encoded requests with it: the kept copies and encodings,
// which is the memory a cached conversation costs between requests.
func Held(m fantasy.Model, run func(*fantasy.EncodeCache)) float64 {
	var before, after runtime.MemStats
	gc := func(s *runtime.MemStats) {
		runtime.GC() // twice: sync.Pool keeps buffers for one cycle
		runtime.GC()
		runtime.ReadMemStats(s)
	}
	gc(&before)
	ec := fantasy.NewEncodeCache(m)
	run(ec)
	gc(&after)
	runtime.KeepAlive(ec)
	return float64(after.HeapAlloc) - float64(before.HeapAlloc)
}
