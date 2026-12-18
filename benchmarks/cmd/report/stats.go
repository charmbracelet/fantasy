package main

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

// sample is every run of one benchmark: metric unit -> values.
type sample struct {
	name    string // e.g. Encode/api=chatcompletions/role=v2
	metrics map[string][]float64
}

// parseBench reads `go test -bench` output (several runs appended) the way
// benchstat does: one line per run, the -GOMAXPROCS suffix dropped.
func parseBench(r io.Reader) (map[string]*sample, error) {
	out := map[string]*sample{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || !strings.HasPrefix(f[0], "Benchmark") || len(f)%2 != 0 {
			continue
		}
		name := strings.TrimPrefix(f[0], "Benchmark")
		if i := strings.LastIndexByte(name, '-'); i > 0 {
			if _, err := strconv.Atoi(name[i+1:]); err == nil {
				name = name[:i]
			}
		}
		if _, err := strconv.Atoi(f[1]); err != nil {
			continue
		}
		s := out[name]
		if s == nil {
			s = &sample{name: name, metrics: map[string][]float64{}}
			out[name] = s
		}
		for i := 2; i+1 < len(f); i += 2 {
			v, err := strconv.ParseFloat(f[i], 64)
			if err != nil {
				continue
			}
			s.metrics[f[i+1]] = append(s.metrics[f[i+1]], v)
		}
	}
	return out, sc.Err()
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := slices.Sorted(slices.Values(xs))
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// medianCI is the distribution-free 95% confidence interval for the
// median from order statistics, as benchstat computes it: the widest
// [x(k), x(n-k+1)] with P(Binomial(n, 1/2) <= k-1) <= 0.025. Below 6
// samples there is none.
func medianCI(xs []float64) (lo, hi float64, ok bool) {
	n := len(xs)
	s := slices.Sorted(slices.Values(xs))
	k, cum := 0, 0.0
	for k <= n {
		next := cum + binom(n, k)/math.Pow(2, float64(n))
		if next > 0.025 {
			break
		}
		cum = next
		k++
	}
	if k < 1 {
		return 0, 0, false
	}
	return s[k-1], s[n-k], true
}

func binom(n, k int) float64 {
	r := 1.0
	for i := 1; i <= k; i++ {
		r = r * float64(n-k+i) / float64(i)
	}
	return r
}

// cell formats the median of xs with its CI as ± percent.
func cell(xs []float64, f func(float64) string) string {
	if len(xs) == 0 {
		return ""
	}
	m := median(xs)
	lo, hi, ok := medianCI(xs)
	if !ok || m == 0 {
		return fmt.Sprintf("%s ±∞ (n=%d)", f(m), len(xs))
	}
	return fmt.Sprintf("%s ±%.0f%%", f(m), 100*math.Max(m-lo, hi-m)/m)
}

// ratio compares medians and marks it ~ when the confidence intervals
// overlap: not a difference this data can claim (benchstat's test is the
// authority; see RUN.md).
func ratio(xs, ref []float64) string {
	if len(xs) == 0 || len(ref) == 0 || median(ref) == 0 {
		return ""
	}
	r := fmt.Sprintf("%.2fx", median(xs)/median(ref))
	alo, ahi, aok := medianCI(xs)
	blo, bhi, bok := medianCI(ref)
	if !aok || !bok || (alo <= bhi && blo <= ahi) {
		return "~" + r
	}
	return r
}

func dur(ns float64) string {
	switch {
	case ns >= 1e9:
		return fmt.Sprintf("%.2f s", ns/1e9)
	case ns >= 1e6:
		return fmt.Sprintf("%.2f ms", ns/1e6)
	case ns >= 1e3:
		return fmt.Sprintf("%.1f µs", ns/1e3)
	}
	return fmt.Sprintf("%.0f ns", ns)
}

func mb(b float64) string { return fmt.Sprintf("%.2f MB", b/1e6) }

func num(x float64) string {
	switch {
	case x >= 1e6:
		return fmt.Sprintf("%.2fM", x/1e6)
	case x >= 1e4:
		return fmt.Sprintf("%.1fk", x/1e3)
	case x >= 100:
		return fmt.Sprintf("%.0f", x)
	}
	return fmt.Sprintf("%.2f", x)
}

func plain(x float64) string { return strconv.FormatFloat(x, 'g', 4, 64) }
