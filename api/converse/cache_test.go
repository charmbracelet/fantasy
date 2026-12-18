package converse

import (
	"bytes"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/enccache/cachetest"
	"charm.land/fantasy/v2/transport"
)

// TestCacheCodecs checks that the EncodeCache codecs compare every field
// and copy without sharing memory, so a new wire field cannot be missed.
func TestCacheCodecs(t *testing.T) {
	cachetest.CheckCodec(t, equalMessage, cloneMessage)
	cachetest.CheckCodec(t, equalTool, cloneTool)
}

func encodeBytes(w any, ec *fantasy.EncodeCache) ([]byte, error) {
	b, release, err := encode(w.(*Request), ec)
	if err != nil {
		return nil, err
	}
	defer release()
	return bytes.Clone(b), nil
}

// encodeBytesNoCopy encodes and releases, returning the body length.
func encodeBytesNoCopy(w *Request, ec *fantasy.EncodeCache) (int, error) {
	b, release, err := encode(w, ec)
	if err != nil {
		return 0, err
	}
	release()
	return len(b), nil
}

func cacheEncoder() cachetest.Encoder {
	return cachetest.Encoder{API: API, Model: &Client{},
		Convert: func(r *fantasy.Request) (any, error) { return NewRequest(r, nil) },
		Encode:  encodeBytes}
}

// FuzzEncodeCache drives changing conversations through the converter
// and checks that cached encoding always gives the uncached bytes.
func FuzzEncodeCache(f *testing.F) {
	for _, s := range cachetest.Seeds() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) { cachetest.Diff(t, data, cacheEncoder()) })
}

// TestEncodeCacheSession checks the client end to end: over a growing
// session, requests carrying an EncodeCache post the uncached bodies.
func TestEncodeCacheSession(t *testing.T) {
	cachetest.Session(t, "us.anthropic.claude-haiku-4-5", func(hc *http.Client) fantasy.Model {
		return &Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: hc}}
	})
}

// BenchmarkEncodeSession encodes the 40 requests of a growing agent
// session in order, without and with an EncodeCache; ns/step is the mean
// per request. step40 is the last request alone, after the cache has
// seen the one before it: the steady state of a long session.
func BenchmarkEncodeSession(b *testing.B) {
	var wires []*Request
	for _, r := range cachetest.SessionRequests("us.anthropic.claude-haiku-4-5", 40) {
		w, err := NewRequest(r, nil)
		if err != nil {
			b.Fatal(err)
		}
		wires = append(wires, w)
	}
	for _, cached := range []bool{false, true} {
		name := "uncached"
		if cached {
			name = "cached"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var ec *fantasy.EncodeCache
				if cached {
					ec = new(fantasy.EncodeCache)
					ec.Bind(&Client{})
				}
				for _, w := range wires {
					if _, err := encodeBytesNoCopy(w, ec); err != nil {
						b.Fatal(err)
					}
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(wires)), "ns/step")
			if cached {
				b.ReportMetric(cachetest.Held(&Client{}, func(ec *fantasy.EncodeCache) {
					for _, w := range wires {
						encodeBytesNoCopy(w, ec)
					}
				}), "held-B")
			}
		})
		b.Run(name+"/step40", func(b *testing.B) {
			b.ReportAllocs()
			last := wires[len(wires)-1]
			var body int
			for b.Loop() {
				var ec *fantasy.EncodeCache
				if cached {
					b.StopTimer()
					ec = new(fantasy.EncodeCache)
					ec.Bind(&Client{})
					encodeBytesNoCopy(wires[len(wires)-2], ec)
					b.StartTimer()
				}
				n, err := encodeBytesNoCopy(last, ec)
				if err != nil {
					b.Fatal(err)
				}
				body = n
			}
			b.ReportMetric(float64(body), "body-B")
		})
	}
}
