package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"charm.land/fantasy/v2/benchmarks/bench"
	"charm.land/fantasy/v2/benchmarks/fixture"
	"charm.land/fantasy/v2/benchmarks/libs"
)

func goCmd(args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}

// tiny lists the one-call programs under cmd/tiny, baseline first.
var tiny = []struct{ dir, name, api string }{
	{"nethttp", "net/http only (baseline)", fixture.OpenAI},
	{"v2chatcompletions", "fantasy v2 chatcompletions", fixture.OpenAI},
	{"v1openaicompat", "fantasy v1 openaicompat", fixture.OpenAI},
	{"openaigo", "openai-go v3", fixture.OpenAI},
	{"v2messages", "fantasy v2 messages", fixture.Anthropic},
	{"v1anthropic", "fantasy v1 anthropic", fixture.Anthropic},
	{"anthropicsdk", "anthropic-sdk-go", fixture.Anthropic},
}

type size struct {
	name         string
	bytes        int64
	pkgs, nonStd int
	modules      int
	ran          bool
	err          error
}

// sizes builds each tiny program stripped, runs it once against a local
// server and counts its dependencies.
func sizes(dir string) []size {
	var out []size
	for _, t := range tiny {
		s := size{name: t.name}
		pkg := "./cmd/tiny/" + t.dir
		bin := filepath.Join(dir, t.dir)
		if _, s.err = goCmd("build", "-trimpath", "-ldflags=-s -w", "-o", bin, pkg); s.err != nil {
			out = append(out, s)
			continue
		}
		if fi, err := os.Stat(bin); err == nil {
			s.bytes = fi.Size()
		}
		srv := bench.Server(fixture.Tiny().Body(t.api))
		got, err := exec.Command(bin, srv.URL).Output()
		srv.Close()
		s.ran = err == nil && strings.Contains(string(got), "ok")
		deps, _ := goCmd("list", "-deps", "-f", "{{.Standard}} {{with .Module}}{{.Path}}{{end}}", pkg)
		mods := map[string]bool{}
		for _, l := range strings.Split(strings.TrimSpace(string(deps)), "\n") {
			s.pkgs++
			std, mod, _ := strings.Cut(l, " ")
			if std == "false" {
				s.nonStd++
			}
			if mod != "" && mod != "charm.land/fantasy/v2/benchmarks" {
				mods[mod] = true
			}
		}
		s.modules = len(mods)
		out = append(out, s)
	}
	return out
}

type session struct {
	name string
	runs []bench.SessionStats
	err  error
}

// sessions runs cmd/session once per library per count, each in its own
// process, against one shared local server.
func sessions(dir string, steps, count int) []session {
	bin := filepath.Join(dir, "session")
	if _, err := goCmd("build", "-o", bin, "./cmd/session"); err != nil {
		return []session{{name: "build", err: err}}
	}
	srv := bench.SessionServer()
	defer srv.Close()
	var out []session
	for _, l := range libs.All {
		s := session{name: l.Name}
		for range count {
			cmd := exec.Command(bin, "-lib", l.Name, "-url", srv.URL, "-steps", fmt.Sprint(steps))
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			raw, err := cmd.Output()
			if err != nil {
				s.err = fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
				break
			}
			var st bench.SessionStats
			if s.err = json.Unmarshal(raw, &st); s.err != nil {
				break
			}
			s.runs = append(s.runs, st)
		}
		out = append(out, s)
	}
	return out
}
