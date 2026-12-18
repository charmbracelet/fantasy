// Package bench holds the workloads every library runs (bench_test.go
// turns them into `go test -bench` benchmarks named
// api=<api>/role=<role>) and the checks that every library sends the same
// request and assembles the same result.
package bench

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// plainBody exposes only Read and Close, so no library's reader gets a
// WriteTo fast path the others lack.
type plainBody struct{ r *bytes.Reader }

func (p *plainBody) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *plainBody) Close() error               { return nil }

// Capture is a RoundTripper that never touches the network: it reads the
// request body with a plain Read loop into a fixed buffer (or keeps it)
// and answers with Reply. It is not safe for concurrent use; see discard.
type Capture struct {
	API   string
	Reply []byte
	Keep  bool
	Body  bytes.Buffer
	N     int64
	buf   []byte
}

func (c *Capture) RoundTrip(r *http.Request) (*http.Response, error) {
	if c.buf == nil {
		c.buf = make([]byte, 32<<10)
	}
	var err error
	if c.Keep {
		c.Body.Reset()
		c.N, err = libs.ReadAll(io.TeeReader(r.Body, &c.Body), c.buf)
	} else {
		c.N, err = libs.ReadAll(r.Body, c.buf)
	}
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	return response(r, c.API, c.Reply), nil
}

func response(r *http.Request, api string, reply []byte) *http.Response {
	return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {bf.ContentType(api)}}, Body: &plainBody{bytes.NewReader(reply)}, Request: r}
}

// discard is Capture for concurrent use: buffers come from a pool, warm
// after the first few calls.
type discard struct {
	api   string
	reply []byte
	bufs  sync.Pool
}

func (d *discard) RoundTrip(r *http.Request) (*http.Response, error) {
	bp, _ := d.bufs.Get().(*[]byte)
	if bp == nil {
		b := make([]byte, 32<<10)
		bp = &b
	}
	_, err := libs.ReadAll(r.Body, *bp)
	d.bufs.Put(bp)
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	return response(r, d.api, d.reply), nil
}

// Server answers every request with frames after draining the body with
// a plain Read loop. trickle writes and flushes one event at a time, as a
// model generating tokens does; otherwise the reply goes out in one write.
func Server(api string, frames [][]byte, trickle bool) *httptest.Server {
	whole := bytes.Join(frames, nil)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		drainRequest(r)
		w.Header().Set("Content-Type", bf.ContentType(api))
		if !trickle {
			w.Write(whole)
			return
		}
		f := w.(http.Flusher)
		for _, fr := range frames {
			w.Write(fr)
			f.Flush()
		}
	}))
}

func send(b *testing.B, c libs.Client, req any, first func()) {
	if _, err := c.Send(context.Background(), req, first); err != nil {
		b.Fatal(err)
	}
}

// build converts conv for c, tools first, as an app does once.
func build(c libs.Client, conv *bf.Conv) any { return c.Build(conv, c.Tools(conv.Tools)) }

// Encode sends the 1.8 MB request through l to a capturing RoundTripper:
// the library's own conversion, encoding and send, plus parsing a
// one-delta reply. The request and the tools are built outside the loop,
// so every iteration sends the identical request (the steady-state best
// case for buffer reuse; see EncodeGrowing).
func Encode(l libs.Lib) func(*testing.B) {
	return func(b *testing.B) {
		rt := &Capture{API: l.API, Reply: bf.Tiny(l.API).Body()}
		c := l.New("http://fake.invalid", &http.Client{Transport: rt})
		req := build(c, bf.Big())
		b.ReportAllocs()
		for b.Loop() {
			send(b, c, req, nil)
		}
		b.ReportMetric(float64(rt.N), "body-bytes")
	}
}

// EncodeGrowing sends the 40 prefixes of the session in turn (1 to 40
// tool turns, 60 KB to 1.8 MB), so buffers never see the same size twice
// in a row; after the first cycle the pools are warm, so this is the
// steady state of a long-running process, not cold growth.
func EncodeGrowing(l libs.Lib) func(*testing.B) {
	return func(b *testing.B) {
		rt := &Capture{API: l.API, Reply: bf.Tiny(l.API).Body()}
		c := l.New("http://fake.invalid", &http.Client{Transport: rt})
		big := bf.Big()
		tools := c.Tools(big.Tools)
		reqs := make([]any, bf.Turns)
		for i := range reqs {
			p := *big
			p.Messages = big.Messages[:1+2*(i+1)]
			reqs[i] = c.Build(&p, tools)
		}
		var total int64
		i := 0
		b.ReportAllocs()
		for b.Loop() {
			send(b, c, reqs[i%len(reqs)], nil)
			total += rt.N
			i++
		}
		b.ReportMetric(float64(total)/float64(i), "body-bytes")
	}
}

// EncodeLoopback sends the 1.8 MB request to an httptest server over
// loopback: the real net/http write path instead of a fake transport.
func EncodeLoopback(l libs.Lib) func(*testing.B) {
	return func(b *testing.B) {
		srv := Server(l.API, bf.Tiny(l.API).Frames(), false)
		defer srv.Close()
		c := l.New(srv.URL, srv.Client())
		req := build(c, bf.Big())
		b.ReportAllocs()
		for b.Loop() {
			send(b, c, req, nil)
		}
	}
}

// EncodeParallel sends the 1.8 MB request from GOMAXPROCS goroutines at
// once through one client, each with its own prebuilt request, and
// reports peak heap objects: what pooled buffers retain under load.
func EncodeParallel(l libs.Lib) func(*testing.B) {
	return func(b *testing.B) {
		rt := &discard{api: l.API, reply: bf.Tiny(l.API).Body()}
		c := l.New("http://fake.invalid", &http.Client{Transport: rt})
		big := bf.Big()
		tools := c.Tools(big.Tools)
		reqs := make(chan any, runtime.GOMAXPROCS(0))
		for range cap(reqs) {
			reqs <- c.Build(big, tools)
		}
		stop := samplePeakHeap()
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			req := <-reqs
			for pb.Next() {
				send(b, c, req, nil)
			}
		})
		b.StopTimer()
		b.ReportMetric(stop()/1e6, "peak-heap-MB")
	}
}

// samplePeakHeap samples heap object bytes (/memory/classes/heap/objects:
// live objects plus dead ones not yet swept, so it depends on GC timing)
// every 2 ms (runtime/metrics does not stop the world) until the returned
// func is called, which returns the peak.
func samplePeakHeap() func() float64 {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	var peak atomic.Uint64
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(2 * time.Millisecond)
		defer t.Stop()
		for {
			metrics.Read(s)
			if v := s[0].Value.Uint64(); v > peak.Load() {
				peak.Store(v)
			}
			select {
			case <-done:
				return
			case <-t.C:
			}
		}
	}()
	return func() float64 {
		close(done)
		<-finished
		return float64(peak.Load())
	}
}

// Parse streams the long reply over loopback, served in one write.
func Parse(l libs.Lib) func(*testing.B) { return parse(l, false) }

// ParseTrickle streams the long reply over loopback one event per write
// and flush, so the client reads small chunks as it would from a model.
func ParseTrickle(l libs.Lib) func(*testing.B) { return parse(l, true) }

func parse(l libs.Lib, trickle bool) func(*testing.B) {
	return func(b *testing.B) {
		spec := bf.Long(l.API)
		frames := spec.Frames()
		srv := Server(l.API, frames, trickle)
		defer srv.Close()
		c := l.New(srv.URL, srv.Client())
		req := build(c, bf.Small())
		// Deltas differ in size by API (Gemini's are ~300 bytes, the
		// others' 6-9), so ns/delta compares libraries within an API and
		// MB/s of the body as sent compares across APIs.
		var n int64
		for _, f := range frames {
			n += int64(len(f))
		}
		b.SetBytes(n)
		b.ReportAllocs()
		for b.Loop() {
			send(b, c, req, nil)
		}
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(spec.Deltas()), "ns/delta")
	}
}

// TTFE measures from the call to the first content delta over loopback,
// on a warm connection, with a small request.
func TTFE(l libs.Lib) func(*testing.B) { return ttfe(l, bf.Small()) }

// TTFEBig is TTFE with the 1.8 MB request, so encoding and sending count.
func TTFEBig(l libs.Lib) func(*testing.B) { return ttfe(l, bf.Big()) }

func ttfe(l libs.Lib, conv *bf.Conv) func(*testing.B) {
	return func(b *testing.B) {
		srv := Server(l.API, bf.Tiny(l.API).Frames(), false)
		defer srv.Close()
		c := l.New(srv.URL, srv.Client())
		req := build(c, conv)
		var total time.Duration
		b.ReportAllocs()
		for b.Loop() {
			t0 := time.Now()
			send(b, c, req, func() { total += time.Since(t0) })
		}
		b.ReportMetric(float64(total.Nanoseconds())/float64(b.N)/1e3, "µs-to-first")
	}
}

var serverBufs = sync.Pool{New: func() any { b := make([]byte, 32<<10); return &b }}

// drainRequest reads a request body on the server side with a pooled
// buffer, so the in-process server adds as little as possible to the
// allocations the benchmark reports.
func drainRequest(r *http.Request) {
	bp := serverBufs.Get().(*[]byte)
	libs.ReadAll(r.Body, *bp)
	serverBufs.Put(bp)
}
