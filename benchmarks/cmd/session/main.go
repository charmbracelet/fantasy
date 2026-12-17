// Command session runs one library through a 30-step agent loop against
// a server started by cmd/report, so its memory numbers are its own.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"syscall"
	"time"

	"charm.land/fantasy/v2/benchmarks/bench"
	"charm.land/fantasy/v2/benchmarks/fixture"
	"charm.land/fantasy/v2/benchmarks/libs"
)

func maxRSS() int64 {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	if runtime.GOOS == "darwin" {
		return ru.Maxrss // bytes
	}
	return ru.Maxrss * 1024 // KiB elsewhere
}

func main() {
	name := flag.String("lib", "", "library name from libs.All")
	url := flag.String("url", "", "server root")
	steps := flag.Int("steps", 30, "agent steps")
	flag.Parse()
	l, ok := libs.Find(*name)
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown lib %q\n", *name)
		os.Exit(2)
	}
	// App-side data is made before the baseline so only the library is measured.
	results := make([]string, *steps)
	for i := range results {
		results[i] = fixture.FileBody(i)
	}
	conv := fixture.Base()
	conv.Messages = make([]fixture.Msg, 0, 1+2**steps)
	conv.Messages = append(conv.Messages, fixture.Msg{Role: "user", Text: "read all the files"})
	c := l.New(*url, &http.Client{})

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start, t0 := maxRSS(), time.Now()
	for i := range *steps {
		res, err := c.Send(context.Background(), c.Build(conv), nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if len(res.Calls) != 1 || res.Text == "" {
			fmt.Fprintf(os.Stderr, "step %d: got %d calls, %d bytes of text\n", i, len(res.Calls), len(res.Text))
			os.Exit(1)
		}
		conv.AddStep(res.Text, res.Calls[0], results[i])
	}
	secs := time.Since(t0).Seconds()
	runtime.ReadMemStats(&after)
	json.NewEncoder(os.Stdout).Encode(bench.SessionStats{
		TotalAlloc: after.TotalAlloc - before.TotalAlloc,
		Mallocs:    after.Mallocs - before.Mallocs,
		NumGC:      uint64(after.NumGC - before.NumGC),
		StartRSS:   start,
		PeakRSS:    maxRSS(),
		Seconds:    secs,
	})
}
