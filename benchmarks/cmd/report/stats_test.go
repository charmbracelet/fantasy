package main

import (
	"math"
	"strings"
	"testing"
)

func seq(lo, hi float64) []float64 {
	var xs []float64
	for x := lo; x <= hi; x++ {
		xs = append(xs, x)
	}
	return xs
}

func TestMedian(t *testing.T) {
	if !math.IsNaN(median(nil)) {
		t.Error("median of nothing is not NaN")
	}
	for _, tc := range []struct {
		xs   []float64
		want float64
	}{
		{[]float64{3}, 3},
		{[]float64{3, 1, 2}, 2},
		{[]float64{4, 1, 3, 2}, 2.5},
	} {
		if got := median(tc.xs); got != tc.want {
			t.Errorf("median(%v) = %v, want %v", tc.xs, got, tc.want)
		}
	}
}

func TestBinom(t *testing.T) {
	for _, tc := range []struct{ n, k, want int }{{10, 0, 1}, {10, 3, 120}, {10, 10, 1}, {20, 10, 184756}} {
		if got := binom(tc.n, tc.k); got != float64(tc.want) {
			t.Errorf("binom(%d,%d) = %v, want %d", tc.n, tc.k, got, tc.want)
		}
	}
}

// TestMedianCI checks the order statistics against the binomial tables
// benchstat uses: P(Bin(n,1/2) <= k-1) <= 0.025 for the widest k.
func TestMedianCI(t *testing.T) {
	for _, tc := range []struct {
		n      int
		ok     bool
		lo, hi float64 // 1-based order statistics
	}{
		{1, false, 0, 0},
		{5, false, 0, 0}, // P(Bin(5)=0) = 1/32 > 0.025
		{6, true, 1, 6},  // 1/64 <= 0.025 < 7/64
		{10, true, 2, 9}, // 11/1024 <= 0.025 < 56/1024
		{20, true, 6, 15},
	} {
		xs := seq(1, float64(tc.n))
		// Reverse so the function has to sort.
		for i, j := 0, len(xs)-1; i < j; i, j = i+1, j-1 {
			xs[i], xs[j] = xs[j], xs[i]
		}
		lo, hi, ok := medianCI(xs)
		if ok != tc.ok || (ok && (lo != tc.lo || hi != tc.hi)) {
			t.Errorf("n=%d: [%v, %v] ok=%v, want [%v, %v] ok=%v", tc.n, lo, hi, ok, tc.lo, tc.hi, tc.ok)
		}
	}
}

func TestCell(t *testing.T) {
	if got := cell(seq(1, 10), plain); got != "5.5 ±64%" { // CI [2, 9]: 3.5/5.5
		t.Errorf("cell = %q", got)
	}
	if got := cell([]float64{100, 100, 100, 100, 100, 100}, plain); got != "100 ±0%" {
		t.Errorf("cell = %q", got)
	}
	if got := cell(seq(1, 3), plain); got != "2 ±∞ (n=3)" {
		t.Errorf("cell = %q", got)
	}
	if got := cell(nil, plain); got != "" {
		t.Errorf("cell(nil) = %q", got)
	}
}

func TestRatio(t *testing.T) {
	base := seq(100, 109)
	if got := ratio(seq(200, 209), base); got != "1.96x" { // 204.5 / 104.5
		t.Errorf("disjoint: %q", got)
	}
	if got := ratio(seq(105, 114), base); !strings.HasPrefix(got, "~") {
		t.Errorf("overlapping intervals should be marked ~: %q", got)
	}
	if got := ratio(seq(1, 3), base); !strings.HasPrefix(got, "~") {
		t.Errorf("too few samples should be marked ~: %q", got)
	}
	if got := ratio(nil, base); got != "" {
		t.Errorf("no data: %q", got)
	}
}

func TestParseBench(t *testing.T) {
	in := `goos: darwin
pkg: charm.land/fantasy/v2/benchmarks/bench
BenchmarkSign/api=converse/role=v2-4   	     100	    596203 ns/op	3041.67 MB/s	    4453 B/op	      54 allocs/op
BenchmarkSign/api=converse/role=v2-4   	     100	    600000 ns/op	3000.00 MB/s	    4453 B/op	      54 allocs/op
BenchmarkTTFE/api=messages/role=sdk-4  	     100	     20000 ns/op	        18.5 µs-to-first	  9000 B/op	      90 allocs/op
--- FAIL: BenchmarkBroken
BenchmarkBroken-4 	 x 	 1 ns/op
PASS
`
	got, err := parseBench(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d benchmarks, want 2: %v", len(got), got)
	}
	s := got["Sign/api=converse/role=v2"]
	if s == nil {
		t.Fatal("GOMAXPROCS suffix not stripped")
	}
	if ns := s.metrics["ns/op"]; len(ns) != 2 || ns[0] != 596203 || ns[1] != 600000 {
		t.Errorf("ns/op = %v", ns)
	}
	if a := s.metrics["allocs/op"]; len(a) != 2 || a[0] != 54 {
		t.Errorf("allocs/op = %v", a)
	}
	if v := got["TTFE/api=messages/role=sdk"].metrics["µs-to-first"]; len(v) != 1 || v[0] != 18.5 {
		t.Errorf("custom metric = %v", v)
	}
}
