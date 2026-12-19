package fantasytest

import (
	"context"
	_ "embed"
	"iter"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
)

// Scenario names, for Target.Skip. The set is fixed for v2: a Target
// that passes today keeps passing, and any scenario added later will be
// opt-in.
const (
	ScenarioText              = "text"
	ScenarioStreaming         = "streaming"
	ScenarioTool              = "tool"
	ScenarioParallelTools     = "parallel_tools"
	ScenarioThinkingTool      = "thinking_tool"
	ScenarioThinkingPersist   = "thinking_persist"
	ScenarioCache             = "cache"
	ScenarioImage             = "image"
	ScenarioStructuredOutput  = "structured_output"
	ScenarioStopSequences     = "stop_sequences"
	ScenarioMaxTokens         = "max_tokens"
	ScenarioMaxTokensTool     = "max_tokens_tool"
	ScenarioErrorAuth         = "error_auth"
	ScenarioErrorUnknownModel = "error_unknown_model"

	// ScenarioCitations is opt-in: Conformance runs it only for a Target
	// that lists it in OptIn, since it needs Target.WebSearch and a model
	// that cites its sources. Scenarios added after v2's fixed set are
	// opt-in the same way.
	ScenarioCitations = "citations"
)

// Target is a Model under conformance test, with what the scenarios need
// to know about the API behind it.
type Target struct {
	// New builds the model with key, sending HTTP requests through rt.
	// Models that make no HTTP requests may ignore rt.
	New func(key string, rt http.RoundTripper) fantasy.Model
	// API is the wire API name in the model's Producers.
	API string
	// Model is the model id the scenarios request.
	Model string

	// Dir holds the target's cassettes, one <scenario>.json each,
	// relative to the test's working directory. Scenarios replay them,
	// or record them when Recording reports true. A scenario without a
	// cassette fails; list it in Skip or record it.
	Dir string
	// Direct runs every scenario against New's model without cassettes,
	// one at a time: for local servers and models that are not
	// HTTP-based. Exactly one of Dir and Direct must be set.
	Direct bool
	// Key is the credential New gets when recording or in Direct runs;
	// replays get "replay-key". Read it from wherever you keep it.
	Key string
	// Upstream is the transport below the recorder, or below the request
	// capture in Direct runs; nil means http.DefaultTransport. It may
	// send requests to another host (a staging deployment) while
	// cassettes keep the URL the client built.
	Upstream http.RoundTripper
	// Options configure the recording and replay of every scenario.
	Options []Option

	// Reasoning says how the model's reasoning comes back and is replayed;
	// ReasoningNone skips the thinking scenarios.
	Reasoning ReasoningMode
	// MinTokens raises max_tokens in scenarios not about truncation, for
	// models whose reasoning counts against it.
	MinTokens int
	// UnknownModel is what the API answers for a model it does not
	// serve; the zero value skips the error_unknown_model scenario.
	UnknownModel UnknownModel
	// ReportsCache means the API must report prompt cache usage.
	ReportsCache bool
	// CheckRequests, when set, runs after each scenario that passed and
	// sent HTTP requests, with their bodies in order, for wire-level
	// checks the suite cannot make portably, such as cache breakpoints.
	CheckRequests func(t *testing.T, scenario string, bodies [][]byte)
	// Skip maps scenario names to why they do not apply to the target.
	Skip map[string]string
	// OptIn names scenarios outside the default set (ScenarioCitations)
	// to run as well. The default set is fixed, so a Target that passes
	// today keeps passing.
	OptIn []string
	// WebSearch adds the API's own web search tool to a request, for
	// ScenarioCitations. Nil skips that scenario.
	WebSearch func(req *fantasy.Request)
}

// UnknownModel names a model an API does not serve and the kind of error
// it answers with.
type UnknownModel struct {
	Model string
	Kind  fantasy.ErrorKind
}

// ReasoningMode is how a target's reasoning round-trips.
type ReasoningMode uint8

const (
	// ReasoningNone means the model returns no reasoning parts.
	ReasoningNone ReasoningMode = iota
	// ReasoningSigned means reasoning carries an opaque Signature that
	// goes back on the wire verbatim (Anthropic thinking, OpenAI
	// reasoning item ids).
	ReasoningSigned
	// ReasoningSignedBinary means the Signature is binary and goes back
	// base64-encoded (Gemini thought signatures).
	ReasoningSignedBinary
	// ReasoningText means plain reasoning text goes back to the model
	// that wrote it.
	ReasoningText
)

// Conformance runs the scenario suite against tg, one subtest per
// scenario (the Scenario constants). Prompts ask for exact words or
// numbers, so assertions do not depend on a model's phrasing. Every
// stream is checked with Check, and assertions hold for the requests
// and responses at the fantasy level, so any Model can pass. When the
// model sends exactly one HTTP request per call, the scenarios also
// check that what must reach the API (tool results, replayed reasoning)
// is in the request bodies; replays also compare the requests with the
// cassettes, as Replay does.
//
// Record a target's cassettes once with FANTASY_RECORD=1 and commit
// them; plain go test replays them, in parallel.
func Conformance(t *testing.T, tg Target) {
	t.Helper()
	scs := scenarios()
	validate(t, &tg, scs)
	for _, sc := range scs {
		if sc.optIn && !slices.Contains(tg.OptIn, sc.name) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			if why, ok := tg.Skip[sc.name]; ok {
				t.Skip(why)
			}
			if sc.skip != nil {
				if why := sc.skip(&tg); why != "" {
					t.Skip(why)
				}
			}
			if !tg.Direct && !Recording() {
				t.Parallel()
			}
			e := newEnv(t, &tg, sc.name)
			sc.run(e)
			if e.wireSkips > 0 {
				t.Logf("%s: %d wire check(s) skipped", sc.name, e.wireSkips)
			}
			if b := e.Sent(); tg.CheckRequests != nil && len(b) > 0 && !t.Failed() {
				tg.CheckRequests(t, sc.name, b)
			}
		})
	}
}

// validate fails t on a Target that would pass for the wrong reason: a
// misspelled skip, no cassettes, or an unstated choice of live calls.
func validate(t testing.TB, tg *Target, scs []scenario) {
	t.Helper()
	known := func(name string) bool {
		return slices.ContainsFunc(scs, func(sc scenario) bool { return sc.name == name })
	}
	for name := range tg.Skip {
		if !known(name) {
			t.Fatalf("fantasytest: Target.Skip names unknown scenario %q", name)
		}
	}
	for _, name := range tg.OptIn {
		if !known(name) {
			t.Fatalf("fantasytest: Target.OptIn names unknown scenario %q", name)
		}
	}
	switch {
	case tg.New == nil:
		t.Fatalf("fantasytest: Target.New is nil")
	// Direct and Dir are exclusive: exactly one of them must be set.
	case tg.Direct == (tg.Dir != ""):
		t.Fatalf("fantasytest: set exactly one of Target.Dir (cassettes) and Target.Direct")
	case tg.Dir != "" && !Recording():
		if m, _ := filepath.Glob(filepath.Join(tg.Dir, "*.json")); len(m) == 0 {
			if _, err := os.Stat(tg.Dir); err != nil {
				t.Fatalf("fantasytest: Target.Dir: %v", err)
			}
			t.Fatalf("fantasytest: no cassettes in %s; record them with FANTASY_RECORD=1", tg.Dir)
		}
	}
}

// wishPNG is a yellow star, for the image scenario.
//
//go:embed testdata/wish.png
var wishPNG []byte

// env is what a scenario runs with.
type env struct {
	T      *testing.T
	Target *Target
	// Model is the client wrapped in the stream contract checker.
	Model fantasy.Model

	key  string
	rt   http.RoundTripper
	spy  *spy
	mu   sync.Mutex
	reqs []fantasy.Request
	logs [][]fantasy.Event
	// wireSkips counts the wire-level assertions that could not be made
	// because Wire had no one-to-one request bodies.
	wireSkips int
}

func newEnv(t *testing.T, tg *Target, scenario string) *env {
	e := &env{T: t, Target: tg, key: tg.Key}
	path := filepath.Join(tg.Dir, scenario+".json")
	var rt http.RoundTripper
	switch {
	case tg.Direct:
		rt = tg.Upstream
		if rt == nil {
			rt = http.DefaultTransport
		}
	case Recording():
		rt = Record(t, path, tg.Upstream, tg.Options...)
	default:
		e.key = "replay-key"
		rt = Replay(t, path, tg.Options...)
	}
	e.spy = &spy{next: rt}
	e.rt = e.spy
	e.Model = e.check(tg.New(e.key, e.rt))
	return e
}

// check wraps m in the contract checker and logs each call's request and
// events.
func (e *env) check(m fantasy.Model) fantasy.Model {
	checked := check(e.T, e.Target.API, m, func(evs []fantasy.Event) {
		e.mu.Lock()
		e.logs = append(e.logs, evs)
		e.mu.Unlock()
	})
	return fantasy.ModelFunc(func(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		r := *req
		r.Messages = slices.Clone(req.Messages)
		e.mu.Lock()
		e.reqs = append(e.reqs, r)
		e.mu.Unlock()
		return checked.Stream(ctx, req)
	})
}

// Client returns a model built with key instead of the real one, over the
// same transport.
func (e *env) Client(key string) fantasy.Model { return e.check(e.Target.New(key, e.rt)) }

// Request returns a request for the target model, with max_tokens raised
// to Target.MinTokens.
func (e *env) Request(maxTokens int, msgs ...fantasy.Message) fantasy.Request {
	return fantasy.Request{Model: e.Target.Model, MaxTokens: max(maxTokens, e.Target.MinTokens), Messages: msgs}
}

// Sent returns the HTTP request bodies sent so far.
func (e *env) Sent() [][]byte { return e.spy.bodies() }

// Wire returns the HTTP request bodies when there is exactly one per
// model call, so body i belongs to call i; otherwise nil, and wire-level
// assertions do not apply.
func (e *env) Wire() [][]byte {
	b := e.Sent()
	if len(b) == 0 || len(b) != len(e.Requests()) {
		return nil
	}
	return b
}

// wire is Wire for a scenario that asserts on the wire: it returns the
// bodies, or nil after recording the skipped assertion. A target replaying
// its own cassettes does send HTTP requests, so there a missing or
// mismatched set of bodies means the assertion would pass without
// checking anything, and it fails the scenario instead.
func (e *env) wire(what string) [][]byte {
	if w := e.Wire(); w != nil {
		return w
	}
	e.wireSkips++
	if e.Target.Dir != "" && !Recording() {
		e.T.Errorf("cannot check that %s on the wire: %d HTTP requests for %d model calls", what, len(e.Sent()), len(e.Requests()))
	} else {
		e.T.Logf("wire check skipped (%s): %d HTTP requests for %d model calls", what, len(e.Sent()), len(e.Requests()))
	}
	return nil
}

// Requests returns the fantasy requests of every model call so far.
func (e *env) Requests() []fantasy.Request {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.reqs)
}

// Calls returns the events of every model call so far.
func (e *env) Calls() [][]fantasy.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.logs)
}

// Context is the scenario's context.
func (e *env) Context() context.Context { return e.T.Context() }
