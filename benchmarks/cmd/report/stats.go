package main

import (
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// stat is the per-metric median of several testing.Benchmark runs.
type stat struct {
	ns, bytes, allocs float64
	extra             map[string]float64
	failed            bool
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	slices.Sort(xs)
	n := len(xs)
	if n%2 == 1 {
		return xs[n/2]
	}
	return (xs[n/2-1] + xs[n/2]) / 2
}

func runBench(f func(*testing.B), count int) stat {
	var ns, bytes, allocs []float64
	extra := map[string][]float64{}
	for range count {
		r := testing.Benchmark(f)
		if r.N == 0 {
			return stat{failed: true}
		}
		ns = append(ns, float64(r.T.Nanoseconds())/float64(r.N))
		bytes = append(bytes, float64(r.MemBytes)/float64(r.N))
		allocs = append(allocs, float64(r.MemAllocs)/float64(r.N))
		for k, v := range r.Extra {
			extra[k] = append(extra[k], v)
		}
	}
	s := stat{ns: median(ns), bytes: median(bytes), allocs: median(allocs), extra: map[string]float64{}}
	for k, v := range extra {
		s.extra[k] = median(v)
	}
	return s
}

// machine describes the host for the report header.
func machine() []string {
	cpu := runtime.GOARCH
	if out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
		cpu = strings.TrimSpace(string(out))
	} else if out, err := exec.Command("sh", "-c", "grep -m1 'model name' /proc/cpuinfo | cut -d: -f2").Output(); err == nil && len(out) > 0 {
		cpu = strings.TrimSpace(string(out))
	}
	return []string{
		"CPU: " + cpu + " (" + strconv.Itoa(runtime.NumCPU()) + " logical, GOMAXPROCS " + strconv.Itoa(runtime.GOMAXPROCS(0)) + ")",
		"OS/arch: " + runtime.GOOS + "/" + runtime.GOARCH,
		"Go: " + runtime.Version(),
	}
}

// load returns the 1-minute load average and the raw uptime line.
func load() (float64, string) {
	out, err := exec.Command("uptime").Output()
	if err != nil {
		return 0, "unknown"
	}
	line := strings.TrimSpace(string(out))
	i := strings.LastIndex(line, "load average")
	if i < 0 {
		return 0, line
	}
	rest := strings.TrimLeft(line[i:], "load averages:")
	f := strings.FieldsFunc(rest, func(r rune) bool { return r == ' ' || r == ',' })
	if len(f) == 0 {
		return 0, line
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v, line[i:]
}
