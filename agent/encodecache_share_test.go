package agent

import (
	"bytes"
	"context"
	"io"
	"iter"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/internal/enccache/cachetest"
	"charm.land/fantasy/v2/transport"
)

// bodies records each request body and fails the call, so a test sees
// exactly the bytes a client posts.
type bodies struct {
	mu  sync.Mutex
	got [][]byte
}

func (c *bodies) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.got = append(c.got, b)
	c.mu.Unlock()
	return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
}

// post sends req to m and returns the one body it posted, or nil after
// reporting an error. It may run on any goroutine.
func post(t *testing.T, m fantasy.Model, c *bodies, req *fantasy.Request) []byte {
	t.Helper()
	c.mu.Lock()
	n := len(c.got)
	c.mu.Unlock()
	for range m.Stream(context.Background(), req) {
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.got) != n+1 {
		t.Errorf("%d requests posted, want 1", len(c.got)-n)
		return nil
	}
	return c.got[n]
}

// rewriter is middleware that rewrites every request differently from
// the last, the way redaction or context-trimming middleware might: it
// replaces the first message's text, strips or keeps cache hints, and
// drops a middle message on some calls. It clones before editing, as
// Request.Clone asks, and keeps the cache, as Clone does.
type rewriter struct {
	next fantasy.Model
	n    int
}

func (r *rewriter) Unwrap() fantasy.Model { return r.next }

func (r *rewriter) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	r.n++
	c := req.Clone()
	if len(c.Messages) > 0 && r.n%2 == 1 {
		m := &c.Messages[0]
		m.Parts = []fantasy.Part{fantasy.TextPart("[rewritten " + string(rune('a'+r.n%7)) + "]")}
	}
	if r.n%3 == 0 {
		for i := range c.Messages {
			m := &c.Messages[i]
			m.Parts = slices.Clone(m.Parts)
			for j := range m.Parts {
				m.Parts[j].Cache = nil
			}
		}
	}
	if r.n%4 == 0 && len(c.Messages) > 4 {
		c.Messages = slices.Delete(c.Messages, 2, 3)
	}
	return r.next.Stream(ctx, c)
}

type client struct {
	name string
	new  func(*http.Client) fantasy.Model
}

func clients() []client {
	tr := func(hc *http.Client) transport.Client { return transport.Client{BaseURL: "http://fake", HTTP: hc} }
	return []client{
		{"messages", func(hc *http.Client) fantasy.Model { return &messages.Client{Transport: tr(hc)} }},
		{"chatcompletions", func(hc *http.Client) fantasy.Model { return &chatcompletions.Client{Transport: tr(hc)} }},
		{"responses", func(hc *http.Client) fantasy.Model { return &responses.Client{Transport: tr(hc)} }},
		{"generatecontent", func(hc *http.Client) fantasy.Model { return &generatecontent.Client{Transport: tr(hc)} }},
	}
}

// TestEncodeCacheMiddlewareAndSwitch sends one growing session through
// rewriting middleware, switching api package every few steps, with a
// EncodeCache made anew on some switches and kept on others, so
// encoders also meet another package's state. Every body must equal the
// one sent without a cache.
func TestEncodeCacheMiddlewareAndSwitch(t *testing.T) {
	cs := clients()
	type target struct {
		m fantasy.Model
		c *bodies
	}
	var cached, plain []target
	for _, c := range cs {
		cb, pb := &bodies{}, &bodies{}
		cached = append(cached, target{fantasy.Wrap(c.new(&http.Client{Transport: cb}), func(m fantasy.Model) fantasy.Model { return &rewriter{next: m} }), cb})
		plain = append(plain, target{fantasy.Wrap(c.new(&http.Client{Transport: pb}), func(m fantasy.Model) fantasy.Model { return &rewriter{next: m} }), pb})
	}
	var ec *fantasy.EncodeCache
	for i, req := range cachetest.SessionRequests("gemini-2.5-flash", 30) {
		k := (i / 3) % len(cs)
		if i%3 == 0 && i%2 == 0 { // a new cache on every other switch
			if ec = fantasy.NewEncodeCache(cached[k].m); ec == nil {
				t.Fatalf("NewEncodeCache did not find %s's encoder through the middleware", cs[k].name)
			}
		}
		want := post(t, plain[k].m, plain[k].c, req)
		if want == nil {
			t.FailNow()
		}
		creq := req.Clone()
		creq.EncodeCache = ec
		if got := post(t, cached[k].m, cached[k].c, creq); !bytes.Equal(got, want) {
			t.Fatalf("step %d (%s): cached body differs:\n got %.1000s\nwant %.1000s", i, cs[k].name, got, want)
		}
	}
}

// TestEncodeCacheConcurrent shares one EncodeCache among goroutines that
// send different sessions through different clients of one package at
// once: whoever finds it in use encodes without it, and every body must
// equal the uncached one.
func TestEncodeCacheConcurrent(t *testing.T) {
	for _, c := range clients() {
		t.Run(c.name, func(t *testing.T) {
			reqs := cachetest.SessionRequests("gemini-2.5-flash", 16)
			want := make([][]byte, len(reqs))
			pb := &bodies{}
			pm := c.new(&http.Client{Transport: pb})
			for i, r := range reqs {
				if want[i] = post(t, pm, pb, r); want[i] == nil {
					t.FailNow()
				}
			}
			ec := fantasy.NewEncodeCache(pm)
			if ec == nil {
				t.Fatal("no cache")
			}
			var wg sync.WaitGroup
			for g := range 4 {
				wg.Go(func() {
					cb := &bodies{}
					m := c.new(&http.Client{Transport: cb})
					for round := range 3 {
						for i := range reqs {
							// Each goroutine walks the session from a
							// different start, so the cache keeps seeing
							// histories that are not the last one it kept.
							j := (i + g*5 + round) % len(reqs)
							r := reqs[j].Clone()
							r.EncodeCache = ec
							if got := post(t, m, cb, r); !bytes.Equal(got, want[j]) {
								t.Errorf("goroutine %d request %d: cached body differs", g, j)
								return
							}
						}
					}
				})
			}
			wg.Wait()
		})
	}
}
