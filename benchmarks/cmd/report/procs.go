package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"

	"charm.land/fantasy/v2/benchmarks/session"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

func goCmd(env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}

func modVersion(path string) string {
	out, err := goCmd(nil, "list", "-m", "-f", "{{.Version}}", path)
	if err != nil {
		return "?"
	}
	return strings.TrimSpace(string(out))
}

// sessionAPI is the wire API a cmd/session binary talks.
func sessionAPI(dir string) string {
	if strings.HasPrefix(dir, "agent-") {
		return bf.ChatCompletions
	}
	api, _, _ := strings.Cut(dir, "-")
	return api
}

// sessionSection builds every cmd/session binary (one library each) and
// runs them count times, interleaved and in a different order each round,
// against one server per API.
func sessionSection(dir string, steps, count int) string {
	var w strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&w, format+"\n", a...) }
	ents, err := os.ReadDir("cmd/session")
	if err != nil {
		return fmt.Sprintf("## Sessions\n\nerror: %v\n\n", err)
	}
	var names []string
	for _, e := range ents {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	errs := map[string]error{}
	for _, n := range names {
		if _, err := goCmd(nil, "build", "-o", filepath.Join(dir, "session-"+n), "./cmd/session/"+n); err != nil {
			errs[n] = err
		}
	}
	servers := map[string]*stepServer{}
	defer func() {
		for _, s := range servers {
			s.Close()
		}
	}()
	runs := map[string][]session.Stats{}
	for round := range count {
		order := slices.Clone(names)
		rand.New(rand.NewPCG(uint64(round)+1, 7)).Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		for _, n := range order {
			if errs[n] != nil {
				continue
			}
			api := sessionAPI(n)
			if servers[api] == nil {
				servers[api] = sessionServer(api)
			}
			// Processes run one at a time; each starts at step 1, so every
			// process sees the same replies whatever ran before it.
			servers[api].n.Store(0)
			cmd := exec.Command(filepath.Join(dir, "session-"+n), "-url", servers[api].URL, "-steps", fmt.Sprint(steps))
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			raw, err := cmd.Output()
			if err != nil {
				errs[n] = fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
				continue
			}
			var st session.Stats
			if err := json.Unmarshal(raw, &st); err != nil {
				errs[n] = err
				continue
			}
			runs[n] = append(runs[n], st)
		}
	}

	p("## Agent sessions (%d steps)", steps)
	p("")
	p("One binary per library (`cmd/session/<api>-<role>`, linking only that adapter), %d processes each, interleaved in a shuffled order per round. Each step converts the growing history (tools converted once, before the baseline) to the library's types, streams a reply of 20 recorded text deltas and one view call, and appends a 40 KB tool result; `agent-*` run each library's own agent loop instead. Columns are medians ±95%% CI.", count)
	p("")
	p("- **bytes allocated** is cumulative (`TotalAlloc` delta): garbage-collector work, not memory held.")
	p("- **peak heap in use** is the largest `HeapInuse` (heap objects plus unused span space) sampled every 1 ms during the loop: memory actually held.")
	p("- **peak RSS** is the process high-water mark from `getrusage` (includes the runtime and binary pages); **RSS growth** subtracts the RSS before the loop.")
	p("")
	p("| Binary | bytes allocated | vs v2 | mallocs | GCs | peak heap in use | vs v2 | RSS before | peak RSS | vs v2 | RSS growth | wall time |")
	p("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	get := func(rs []session.Stats, f func(session.Stats) float64) []float64 {
		xs := make([]float64, len(rs))
		for i, r := range rs {
			xs[i] = f(r)
		}
		return xs
	}
	alloc := func(r session.Stats) float64 { return float64(r.BytesAllocated) }
	heap := func(r session.Stats) float64 { return float64(r.PeakHeapInuse) }
	rss := func(r session.Stats) float64 { return float64(r.PeakRSS) }
	for _, n := range names {
		if errs[n] != nil {
			p("| %s | error: %v |||||||||||", n, strings.ReplaceAll(errs[n].Error(), "\n", " "))
			continue
		}
		rs := runs[n]
		ref := runs[strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(n, "-v1"), "-sdk"), "-v2")+"-v2"]
		p("| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |", n,
			cell(get(rs, alloc), mb), ratio(get(rs, alloc), get(ref, alloc)),
			cell(get(rs, func(r session.Stats) float64 { return float64(r.Mallocs) }), num),
			cell(get(rs, func(r session.Stats) float64 { return float64(r.NumGC) }), plain),
			cell(get(rs, heap), mb), ratio(get(rs, heap), get(ref, heap)),
			cell(get(rs, func(r session.Stats) float64 { return float64(r.StartRSS) }), mb),
			cell(get(rs, rss), mb), ratio(get(rs, rss), get(ref, rss)),
			cell(get(rs, func(r session.Stats) float64 { return float64(r.PeakRSS - r.StartRSS) }), mb),
			cell(get(rs, func(r session.Stats) float64 { return r.Seconds * 1e9 }), dur))
	}
	p("")
	return w.String()
}

// stepServer answers request n (counted from 1, reset per process) with
// bf.Step(api, n).
type stepServer struct {
	*httptest.Server
	n *atomic.Int64
}

func sessionServer(api string) *stepServer {
	n := new(atomic.Int64)
	return &stepServer{n: n, Server: httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 32<<10)
		for {
			if _, err := r.Body.Read(buf); err != nil {
				break
			}
		}
		w.Header().Set("Content-Type", bf.ContentType(api))
		w.Write(bf.Step(api, int(n.Add(1))).Body())
	}))}
}

// tinyServer answers the first request with a view call and later ones
// with text, so agent programs run one tool round trip.
func tinyServer(api string, agent bool) *httptest.Server {
	var n atomic.Int64
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 32<<10)
		for {
			if _, err := r.Body.Read(buf); err != nil {
				break
			}
		}
		w.Header().Set("Content-Type", bf.ContentType(api))
		switch {
		case !agent:
			w.Write(bf.Tiny(api).Body())
		case n.Add(1) == 1:
			w.Write(bf.Step(api, 1).Body())
		default:
			w.Write(bf.Final(api).Body())
		}
	}))
}

type tinyProg struct{ dir, name, api string }

// tinyProgs lists cmd/tiny: net/http first (the baseline), then per API
// one streaming call and an agent with tools, for each library.
func tinyProgs() []tinyProg {
	ents, _ := os.ReadDir("cmd/tiny")
	out := []tinyProg{{"nethttp", "net/http only (baseline)", bf.ChatCompletions}}
	for _, e := range ents {
		if !e.IsDir() || e.Name() == "nethttp" || e.Name() == "internal" {
			continue
		}
		api, _, _ := strings.Cut(strings.TrimPrefix(e.Name(), "agent-"), "-")
		out = append(out, tinyProg{e.Name(), e.Name(), api})
	}
	return out
}

// platforms are fixed, not host-relative, so reports from different
// machines line up column for column.
var platforms = []struct{ goos, goarch string }{{"darwin", "arm64"}, {"linux", "amd64"}, {"linux", "arm64"}}

// sizeSection builds each tiny program stripped for darwin/arm64 and two
// Linux targets, runs a host build once against a local server and
// counts its dependencies.
func sizeSection(dir string) string {
	var w strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&w, format+"\n", a...) }
	p("## Binary size and dependencies")
	p("")
	p("`cmd/tiny/<api>-<role>` makes one streaming call; `cmd/tiny/agent-<api>-<role>` is a small agent: three tools (view, ls, edit), a tool loop of up to four steps, with each library's own agent where it has one. Built with `CGO_ENABLED=0 go build -trimpath -ldflags='-s -w'`; a host build runs once against a local server (`ran`). Packages from `go list -deps`; modules excludes this one.")
	p("")
	p("| Program | darwin/arm64 | linux/amd64 | linux/arm64 | vs net/http (amd64) | packages | non-std | modules | ran |")
	p("|---|---:|---:|---:|---:|---:|---:|---:|---|")
	var base int64
	for _, t := range tinyProgs() {
		pkg := "./cmd/tiny/" + t.dir
		var sizes [3]int64
		var berr error
		hostBin := filepath.Join(dir, "tiny-"+t.dir+"-host")
		builtHost := false
		for i, pl := range platforms {
			bin := filepath.Join(dir, fmt.Sprintf("tiny-%s-%d", t.dir, i))
			env := []string{"CGO_ENABLED=0", "GOOS=" + pl.goos, "GOARCH=" + pl.goarch}
			if _, err := goCmd(env, "build", "-trimpath", "-ldflags=-s -w", "-o", bin, pkg); err != nil {
				berr = err
				break
			}
			if fi, err := os.Stat(bin); err == nil {
				sizes[i] = fi.Size()
			}
			if pl.goos == runtime.GOOS && pl.goarch == runtime.GOARCH {
				hostBin, builtHost = bin, true
			}
		}
		if berr == nil && !builtHost {
			_, berr = goCmd([]string{"CGO_ENABLED=0"}, "build", "-trimpath", "-o", hostBin, pkg)
		}
		if berr != nil {
			p("| %s | error: %v ||||||||", t.name, strings.ReplaceAll(berr.Error(), "\n", " "))
			continue
		}
		if t.dir == "nethttp" {
			base = sizes[1]
		}
		srv := tinyServer(t.api, strings.HasPrefix(t.dir, "agent-"))
		got, err := exec.Command(hostBin, srv.URL).CombinedOutput()
		srv.Close()
		ran := err == nil && strings.Contains(string(got), "ok")
		deps, _ := goCmd(nil, "list", "-deps", "-f", "{{.Standard}} {{with .Module}}{{.Path}}{{end}}", pkg)
		var pkgs, nonStd int
		mods := map[string]bool{}
		for _, l := range strings.Split(strings.TrimSpace(string(deps)), "\n") {
			pkgs++
			std, mod, _ := strings.Cut(l, " ")
			if std == "false" {
				nonStd++
			}
			if mod != "" && mod != "charm.land/fantasy/v2/benchmarks" {
				mods[mod] = true
			}
		}
		p("| %s | %s | %s | %s | +%s | %d | %d | %d | %v |", t.name, mb(float64(sizes[0])), mb(float64(sizes[1])), mb(float64(sizes[2])),
			mb(float64(sizes[1]-base)), pkgs, nonStd, len(mods), ran)
	}
	p("")
	return w.String()
}
