package converse

import (
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/benchfixture"
)

// The fixtures are internal/benchfixture's, shared with every API package
// and with benchmarks/: a ~1.8 MB request of real Go source and a long
// stream tiled from recorded Converse events. framing_bench_test.go runs
// the same stream through the eventstream decoder and HTTP.

const benchModel = "us.anthropic.claude-haiku-4-5"

func benchRequest() *fantasy.Request {
	r := benchfixture.Request(benchfixture.Big())
	r.Model = benchModel
	r.System[0].Cache = &fantasy.CacheHint{}
	return r
}

// BenchmarkEncode is conversion plus encoding of a ~1.8 MB request.
func BenchmarkEncode(b *testing.B) {
	req := benchRequest()
	var n int
	b.ReportAllocs()
	for b.Loop() {
		w, err := NewRequest(req, nil)
		if err != nil {
			b.Fatal(err)
		}
		body, release, err := encode(w, nil)
		if err != nil {
			b.Fatal(err)
		}
		n = len(body)
		release()
	}
	b.ReportMetric(float64(n), "body-bytes")
}

// byteSource replays pre-built events without allocating per event.
type byteSource struct {
	typ, data [][]byte
	i         int
}

func (s *byteSource) Next() bool    { s.i++; return s.i <= len(s.typ) }
func (s *byteSource) Event() []byte { return s.typ[s.i-1] }
func (s *byteSource) Data() []byte  { return s.data[s.i-1] }
func (s *byteSource) Err() error    { return nil }

func longSource() (*byteSource, int) {
	spec := benchfixture.Long(benchfixture.Converse)
	src := &byteSource{}
	for _, e := range spec.Events() {
		src.typ = append(src.typ, []byte(e.Name))
		src.data = append(src.data, []byte(e.Data))
	}
	return src, spec.Deltas()
}

// runSource drives the event machine over src and reports whether it
// finished.
func runSource(src *byteSource) bool { return runSourceCapture(src, false) }

func runSourceCapture(src *byteSource, capture bool) bool {
	src.i = 0
	s := &stream{model: "m", capture: capture}
	done := false
	s.run(src, func(e fantasy.Event, err error) bool {
		done = done || e.Kind == fantasy.EventFinish
		return err == nil
	})
	return done
}

// BenchmarkDecode is payload decoding and the event machine, without
// eventstream framing (BenchmarkStreamParseFramed adds it).
func BenchmarkDecode(b *testing.B) {
	src, deltas := longSource()
	b.ReportAllocs()
	for b.Loop() {
		if !runSource(src) {
			b.Fatal("no finish")
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(deltas), "ns/delta")
}

// BenchmarkDecodeCaptureExtra is BenchmarkDecode with Options.CaptureExtra
// on: the cost of copying unmodeled response members into ResponseInfo.Extra.
func BenchmarkDecodeCaptureExtra(b *testing.B) {
	src, deltas := longSource()
	b.ReportAllocs()
	for b.Loop() {
		if !runSourceCapture(src, true) {
			b.Fatal("no finish")
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(deltas), "ns/delta")
}
