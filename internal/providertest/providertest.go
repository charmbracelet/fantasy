// Package providertest is the provider conformance suite: one table of
// scenarios that every fantasy.Model implementation runs, live to record
// cassettes and offline (the default) by replaying them.
//
// Record with `go test -tags live -run Conformance ./...` or
// FANTASY_RECORD=1; replay with plain `go test`. Replay also checks that
// the requests we send still match the recorded ones, so encoding
// regressions fail offline.
package providertest

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/testenv"
)

// Target is one provider under test.
type Target struct {
	// Name is the cassette directory under testdata/cassettes/v2.
	Name string
	// API is the wire API name, used to check Reasoning.Producer.
	API string
	// Model is the model id sent in fantasy.Request.Model.
	Model string
	// KeyEnv names the API key variable read when recording; empty means
	// the server needs no key.
	KeyEnv string
	// Reasoning says how the model's reasoning comes back and is replayed;
	// ReasoningNone skips the thinking scenarios.
	Reasoning ReasoningMode
	// MinTokens raises max_tokens in scenarios not about truncation, for
	// models whose reasoning counts against it.
	MinTokens int
	// ExplicitCache means the API takes cache breakpoints on the wire
	// (cache_control on system and tools).
	ExplicitCache bool
	// New builds a client with key over rt.
	New func(key string, rt http.RoundTripper) fantasy.Model
	// UnknownModel is a model id the API does not serve, and
	// UnknownModelKind the error kind it answers with.
	UnknownModel     string
	UnknownModelKind fantasy.ErrorKind
	// ReportsCache means the API must report prompt cache usage.
	ReportsCache bool
	// WebSearch holds the options that enable server-side web search;
	// nil skips the web search scenario.
	WebSearch []fantasy.Option
	// Skip maps scenario names to why they do not apply.
	Skip map[string]string
	// Upstream is the transport below the recorder when recording; nil
	// means http.DefaultTransport. It may send requests elsewhere (a
	// staging host) while the cassette keeps the URL the client built.
	Upstream http.RoundTripper
}

// ReasoningMode is how a target's reasoning round-trips.
type ReasoningMode uint8

const (
	ReasoningNone         ReasoningMode = iota
	ReasoningSigned                     // opaque signatures replayed verbatim (Anthropic)
	ReasoningSignedBinary               // opaque binary signatures, base64 on the wire (Gemini)
	ReasoningText                       // plain reasoning text replayed to the same model
)

// Recording reports whether the suite talks to real APIs.
func Recording() bool { return liveTag || os.Getenv("FANTASY_RECORD") == "1" }

// Run runs every scenario against tg.
func Run(t *testing.T, tg Target) {
	for _, sc := range Scenarios() {
		t.Run(sc.Name, func(t *testing.T) {
			if why, ok := tg.Skip[sc.Name]; ok {
				t.Skip(why)
			}
			if !Recording() {
				t.Parallel()
			}
			sc.Run(newEnv(t, &tg, sc.Name))
		})
	}
}

// Env is what a scenario runs with.
type Env struct {
	T      *testing.T
	Target *Target
	// Model is the client wrapped in the stream contract checker.
	Model fantasy.Model

	key  string
	rt   http.RoundTripper
	spy  *spy
	mu   sync.Mutex
	logs [][]fantasy.Event
}

func newEnv(t *testing.T, tg *Target, scenario string) *Env {
	path := filepath.Join(moduleRoot(t), "testdata", "cassettes", "v2", safeName(tg.Name), safeName(scenario)+".json")
	e := &Env{T: t, Target: tg}
	if Recording() {
		if tg.KeyEnv != "" {
			e.key = testenv.Key(t, tg.KeyEnv)
		}
		rec := &cassette.Recorder{Next: tg.Upstream}
		t.Cleanup(func() {
			if err := rec.Save(path); err != nil {
				t.Error(err)
			}
		})
		e.spy = &spy{next: rec}
	} else {
		is, err := cassette.Load(path)
		if errors.Is(err, fs.ErrNotExist) {
			t.Skipf("no cassette %s; record with -tags live", path)
		}
		if err != nil {
			t.Fatal(err)
		}
		e.key = "replay-key"
		e.spy = &spy{next: cassette.NewReplayer(is)}
		t.Cleanup(func() { checkRequests(t, e.spy.sent(), is) })
	}
	e.rt = e.spy
	e.Model = e.check(tg.New(e.key, e.rt))
	return e
}

// Client returns a model built with key instead of the real one, over the
// same recording or replaying transport.
func (e *Env) Client(key string) fantasy.Model { return e.check(e.Target.New(key, e.rt)) }

// Request returns a request for the target model, with max_tokens raised
// to Target.MinTokens.
func (e *Env) Request(maxTokens int, msgs ...fantasy.Message) fantasy.Request {
	return fantasy.Request{Model: e.Target.Model, MaxTokens: max(maxTokens, e.Target.MinTokens), Messages: msgs}
}

// Sent returns the request bodies sent so far.
func (e *Env) Sent() [][]byte {
	var out [][]byte
	for _, r := range e.spy.sent() {
		out = append(out, r.body)
	}
	return out
}

// Calls returns the events of every model call so far.
func (e *Env) Calls() [][]fantasy.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.logs)
}

// Context is the scenario's context.
func (e *Env) Context() context.Context { return e.T.Context() }

type sentRequest struct {
	method, url string
	header      http.Header
	body        []byte
}

// spy records what the client sends, before the recorder or replayer.
type spy struct {
	next http.RoundTripper
	mu   sync.Mutex
	reqs []sentRequest
}

func (s *spy) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, sentRequest{req.Method, req.URL.String(), req.Header.Clone(), body})
	s.mu.Unlock()
	return s.next.RoundTrip(req)
}

func (s *spy) sent() []sentRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reqs)
}

// checkRequests compares what replay sent with what was recorded: method,
// URL, non-secret headers and the JSON body, semantically.
func checkRequests(t *testing.T, sent []sentRequest, rec []cassette.Interaction) {
	if len(sent) != len(rec) {
		t.Errorf("sent %d requests, cassette has %d", len(sent), len(rec))
	}
	for i := range min(len(sent), len(rec)) {
		s, r := &sent[i], &rec[i].Request
		if s.method != r.Method || s.url != r.URL {
			t.Errorf("request %d: %s %s, recorded %s %s", i, s.method, s.url, r.Method, r.URL)
		}
		if got, want := cassette.Scrub(s.header), canonical(r.Headers); !reflect.DeepEqual(got, want) {
			t.Errorf("request %d headers:\n got %v\nwant %v", i, got, want)
		}
		want := []byte(r.Body)
		if len(r.Body64) > 0 {
			want = r.Body64
		}
		for _, d := range BodyDiff(s.body, want) {
			t.Errorf("request %d body: %s", i, d)
		}
	}
}

func canonical(h map[string][]string) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, v := range h {
		out[http.CanonicalHeaderKey(k)] = v
	}
	return out
}

// BodyDiff lists the differences between two JSON documents by path;
// bodies that are not JSON are compared byte for byte.
func BodyDiff(got, want []byte) []string {
	var g, w any
	if json.Unmarshal(got, &g) != nil || json.Unmarshal(want, &w) != nil {
		if !bytes.Equal(got, want) {
			return []string{fmt.Sprintf("got %q, want %q", got, want)}
		}
		return nil
	}
	var diffs []string
	var walk func(path string, a, b any)
	walk = func(path string, a, b any) {
		switch bv := b.(type) {
		case map[string]any:
			av, ok := a.(map[string]any)
			if !ok {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want an object", path, short(a)))
				return
			}
			keys := slices.Sorted(maps.Keys(av))
			for k := range maps.Keys(bv) {
				if _, ok := av[k]; !ok {
					keys = append(keys, k)
				}
			}
			for _, k := range keys {
				walk(path+"."+k, av[k], bv[k])
			}
		case []any:
			av, ok := a.([]any)
			if !ok || len(av) != len(bv) {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want %s", path, short(a), short(b)))
				return
			}
			for i := range bv {
				walk(fmt.Sprintf("%s[%d]", path, i), av[i], bv[i])
			}
		default:
			if !reflect.DeepEqual(a, b) {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want %s", path, short(a), short(b)))
			}
		}
	}
	walk("$", g, w)
	return diffs
}

func short(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 200 {
		return string(b[:200]) + "..."
	}
	return string(b)
}

// moduleRoot finds the directory holding the core go.mod.
func moduleRoot(t *testing.T) string {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(b), "module charm.land/fantasy/v2\n") {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("module root not found")
		}
		dir = parent
	}
}

// safeName keeps cassette paths portable: anything outside
// [A-Za-z0-9._-] (':' breaks Windows) becomes '_'.
func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '_'
	}, s)
}
