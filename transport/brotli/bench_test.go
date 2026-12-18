package brotli

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	brrr "github.com/molecule-man/go-brrr"

	"charm.land/fantasy/v2/transport"
)

// step is one agent step pushed through a client compressor and the
// server middleware, without a network in between.
type stepper struct {
	t     testing.TB
	comp  transport.Compressor
	store *MemoryStore
	srv   http.Handler
}

func newStepper(t testing.TB, comp transport.Compressor) *stepper {
	s := &stepper{t: t, comp: comp, store: NewMemoryStore(1<<30, 0)}
	s.srv = DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
	}), s.store, Options{Scope: testScope})
	return s
}

// send returns wire bytes and the time spent encoding and decoding.
func (s *stepper) send(body []byte) (wire int, enc, dec time.Duration) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	start := time.Now()
	out, encoding, ok := s.comp.Compress(req, body)
	enc = time.Since(start)
	if !ok {
		out = body
	}
	req.Body = io.NopCloser(bytes.NewReader(out))
	req.ContentLength = int64(len(out))
	req.Header.Set("Content-Encoding", encoding)
	sent := req.Clone(req.Context())
	rec := httptest.NewRecorder()
	start = time.Now()
	s.srv.ServeHTTP(rec, req)
	dec = time.Since(start)
	if rec.Code != 200 {
		s.t.Fatalf("server answered %d: %s", rec.Code, rec.Body)
	}
	if o, ok := s.comp.(transport.Observer); ok {
		o.Observe(sent, body, rec.Result())
	}
	return len(out), enc, dec
}

type gzipWire struct{}

// Compress mirrors transport.Gzip but is local so the table shows
// stdlib gzip at the same level.
func (gzipWire) Compress(req *http.Request, body []byte) ([]byte, string, bool) {
	var g transport.Gzip
	return g.Compress(req, body)
}

func ms(d time.Duration) string { return fmt.Sprintf("%.1f", float64(d)/1e6) }

func kib(n int) string {
	if n < 10<<10 {
		return fmt.Sprintf("%.1f", float64(n)/1024)
	}
	return fmt.Sprintf("%d", n>>10)
}

// TestWireTable prints bytes on the wire and encode/decode time per step
// for a conversation growing to WIRE_TABLE_MB (default 16) MiB.
// Run: WIRE_TABLE=1 go test -run TestWireTable -v
func TestWireTable(t *testing.T) {
	if os.Getenv("WIRE_TABLE") == "" {
		t.Skip("set WIRE_TABLE=1")
	}
	limit := 16
	fmt.Sscan(os.Getenv("WIRE_TABLE_MB"), &limit)
	conv := newConversation("a", corpus(t, limit<<20+(1<<20)))
	dc := &DictCompressor{}
	dict := newStepper(t, dc)
	gz, br := newStepper(t, gzipWire{}), newStepper(t, Compressor{})
	var b strings.Builder
	fmt.Fprintf(&b, "\n| step | body KiB | gzip KiB | br KiB | dcb KiB | dcb/br | enc ms gzip / br / dcb | dec ms gzip / br / dcb |\n|---|---|---|---|---|---|---|---|\n")
	next := 64 << 10
	var dcbTotal, brTotal, rawTotal int64
	for i := 1; ; i++ {
		body := conv.step()
		dw, de, dd := dict.send(body)
		rawTotal += int64(len(body))
		dcbTotal += int64(dw)
		if len(body) < next {
			continue
		}
		next *= 2
		gw, ge, gd := gz.send(body)
		bw, be, bd := br.send(body)
		brTotal += int64(bw)
		fmt.Fprintf(&b, "| %d | %d | %s | %s | %s | %.3f | %s / %s / %s | %s / %s / %s |\n", i, len(body)>>10, kib(gw), kib(bw), kib(dw),
			float64(dw)/float64(bw), ms(ge), ms(be), ms(de), ms(gd), ms(bd), ms(dd))
		if len(body) >= limit<<20 {
			fmt.Fprintf(&b, "\nwhole conversation (%d steps): raw %d MiB uploaded, dcb %d KiB\n", i, rawTotal>>20, dcbTotal>>10)
			break
		}
	}
	runtime.GC()
	n, held := dc.Held()
	sn, sheld := dict.store.Held()
	fmt.Fprintf(&b, "client DictCompressor: %d entries, %d MiB charged (body + prepared tables)\n", n, held>>20)
	fmt.Fprintf(&b, "server MemoryStore (no eviction, 10 min TTL): %d entries, %d MiB\n", sn, sheld>>20)
	t.Log(b.String())
}

func benchBody(b *testing.B, size int) (prev, body []byte) {
	conv := newConversation("a", corpus(b, size+(1<<20)))
	for {
		next := conv.step()
		if len(next) >= size {
			return prev, next
		}
		prev = next
	}
}

// BenchmarkStep measures one step at 1 and 8 MiB: wire bytes, and the
// client's encode time (dcb includes SHA-256, prefix matching, preparing
// the new chunk's hash tables and copying the body it remembers).
func BenchmarkStep(b *testing.B) {
	for _, size := range []int{1 << 20, 8 << 20} {
		prev, body := benchBody(b, size)
		for _, tc := range []struct {
			name string
			comp func() transport.Compressor
		}{
			{"gzip", func() transport.Compressor { return new(transport.Gzip) }},
			{"br", func() transport.Compressor { return Compressor{} }},
			{"dcb", func() transport.Compressor { return &DictCompressor{} }},
		} {
			b.Run(fmt.Sprintf("%s/%dMiB", tc.name, size>>20), func(b *testing.B) {
				comp := tc.comp()
				if dc, ok := comp.(*DictCompressor); ok {
					// Steady state: prev acknowledged, its earlier chunks prepared.
					req := httptest.NewRequest(http.MethodPost, "/", nil)
					dc.Compress(req, prev)
					sum := sha256.Sum256(prev)
					dc.Observe(req, prev, &http.Response{StatusCode: 200, Header: http.Header{HeaderStored: {sfBytes(sum[:])}}})
					dc.Compress(httptest.NewRequest(http.MethodPost, "/", nil), prev)
				}
				var wire int
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				for b.Loop() {
					out, _, _ := comp.Compress(httptest.NewRequest(http.MethodPost, "/", nil), body)
					wire = len(out)
				}
				b.ReportMetric(float64(wire), "wire-B")
			})
		}
	}
}

// BenchmarkDecode measures the server middleware per step, including the
// SHA-256 it takes to store the body as the next dictionary.
func BenchmarkDecode(b *testing.B) {
	for _, size := range []int{1 << 20, 8 << 20} {
		prev, body := benchBody(b, size)
		store := NewMemoryStore(1<<30, 0)
		ph := sha256.Sum256(prev)
		store.Put(DictKey{Scope: "acct", Hash: ph}, prev)
		// The corpus walks this repository, whose cassettes are repetitive
		// streaming JSON: depending on which file lands in the last step, a
		// dcb step can expand past the default 100:1 bomb guard (on top of
		// the dictionary) and get a 413. The guard has its own tests in
		// dict_test.go; here it would only make the benchmark depend on
		// repository churn, so it is lifted.
		h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) }), store, Options{Scope: testScope, MaxRatio: 1 << 20})
		var gzBuf bytes.Buffer
		zw := gzip.NewWriter(&gzBuf)
		zw.Write(body)
		zw.Close()
		brBody, _, _ := Compressor{}.Compress(nil, body)
		dcbBody, _ := (&entry{hash: ph, chunks: [][]byte{prev}, dicts: make([]*brrr.PreparedDictionary, 1)}).encode(body)
		for _, tc := range []struct {
			enc  string
			wire []byte
		}{{"gzip", gzBuf.Bytes()}, {"br", brBody}, {"dcb", dcbBody}} {
			b.Run(fmt.Sprintf("%s/%dMiB", tc.enc, size>>20), func(b *testing.B) {
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				for b.Loop() {
					req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(tc.wire))
					req.Header.Set("Content-Encoding", tc.enc)
					req.Header.Set(HeaderStore, "?1")
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					if rec.Code != 200 {
						b.Fatal(rec.Code)
					}
				}
			})
		}
	}
}
