package chatcompletions

import (
	"bytes"
	"testing"

	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/internal/jsonw"
)

// growingRequests returns wire requests for the 40 session prefixes, in
// order, each ~40 KB larger than the last (60 KB to 1.8 MB).
func growingRequests(tb testing.TB) []*Request {
	tb.Helper()
	big := benchfixture.Big()
	tools := benchfixture.ToolSpecs(big.Tools)
	out := make([]*Request, 0, benchfixture.Turns)
	for i := 1; i <= benchfixture.Turns; i++ {
		p := *big
		p.Messages = big.Messages[:1+2*i]
		r := benchfixture.Request(&p)
		r.Tools = tools
		w, err := NewRequest(r, nil)
		if err != nil {
			tb.Fatal(err)
		}
		out = append(out, w)
	}
	return out
}

// BenchmarkEncodeGrowing encodes the 40 growing session bodies in order,
// one fresh session per iteration (pool emptied, as at process start),
// so B/op is the growth allocated across one session and body-bytes is
// the mean body.
func BenchmarkEncodeGrowing(b *testing.B) {
	reqs := growingRequests(b)
	var total int
	b.ReportAllocs()
	for b.Loop() {
		encodePool = jsonw.Pool{}
		for _, w := range reqs {
			body, err := encode(w, nil)
			if err != nil {
				b.Fatal(err)
			}
			total += len(body.Bytes())
			body.Release()
		}
	}
	b.ReportMetric(float64(total)/float64(b.N)/float64(len(reqs)), "body-bytes")
}

// TestEncodeGrowingIdentical checks two encodes of the same request give
// identical bytes whether the pool is cold or warm.
func TestEncodeGrowingIdentical(t *testing.T) {
	reqs := growingRequests(t)
	for _, w := range reqs[:4] {
		encodePool = jsonw.Pool{}
		a, err := encode(w, nil)
		if err != nil {
			t.Fatal(err)
		}
		cold := bytes.Clone(a.Bytes())
		a.Release()
		b1, err := encode(w, nil)
		if err != nil {
			t.Fatal(err)
		}
		warm := bytes.Clone(b1.Bytes())
		b1.Release()
		b2, err := encode(w, nil)
		if err != nil {
			t.Fatal(err)
		}
		warm2 := bytes.Clone(b2.Bytes())
		b2.Release()
		if !bytes.Equal(cold, warm) || !bytes.Equal(cold, warm2) {
			t.Fatalf("cold/warm encodings differ (%d vs %d vs %d bytes)", len(cold), len(warm), len(warm2))
		}
	}
}
