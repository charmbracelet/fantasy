package conformance

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

// tb records failures instead of reporting them, so tests can assert
// that a check fails. Cleanups run when the caller calls done.
type tb struct {
	testing.TB
	errs     []string
	cleanups []func()
	skipped  bool
}

func (t *tb) Helper()                      {}
func (t *tb) Errorf(f string, args ...any) { t.errs = append(t.errs, fmt.Sprintf(f, args...)) }
func (t *tb) Fatalf(f string, args ...any) { t.Errorf(f, args...); panic(t) }
func (t *tb) Skipf(f string, args ...any)  { t.skipped = true; panic(t) }
func (t *tb) Cleanup(f func())             { t.cleanups = append(t.cleanups, f) }
func (t *tb) Logf(string, ...any)          {}
func (t *tb) Failed() bool                 { return len(t.errs) > 0 }
func (t *tb) Skipped() bool                { return t.skipped }
func (t *tb) failed(sub string) bool {
	return slices.ContainsFunc(t.errs, func(e string) bool { return strings.Contains(e, sub) })
}
func (t *tb) done() {
	for _, f := range slices.Backward(t.cleanups) {
		f()
	}
}
func (t *tb) run(f func()) {
	defer func() {
		if r := recover(); r != nil && r != t {
			panic(r)
		}
	}()
	f()
}

// TestConformanceFake runs every scenario in Direct mode against a model
// that makes no HTTP requests: a Fake whose Reply answers the way a
// capable model would. It proves the suite asserts on fantasy-level
// requests and responses, not on wire bodies.
func TestConformanceFake(t *testing.T) {
	Conformance(t, Target{
		API:    "fake",
		Model:  "fake-1",
		Direct: true,
		Key:    "good-key",
		New: func(key string, _ http.RoundTripper) fantasy.Model {
			return &fantasytest.Fake{API: "fake", Reply: func(_ context.Context, n int, req *fantasy.Request) fantasytest.Turn {
				return reply(key, n, req)
			}}
		},
		Reasoning:    ReasoningSigned,
		ReportsCache: true,
		UnknownModel: UnknownModel{Model: "fake-nope", Kind: fantasy.ErrNotFound},
		OptIn:        []string{ScenarioCitations},
		// The Fake marks the request the way a WebSearch hook adds an API's
		// search tool.
		WebSearch: func(req *fantasy.Request) { req.SetOption(fakeSearch{}) },
	})
}

// fakeSearch is what the Fake's WebSearch hook adds, where a real target
// adds its API's search tool.
type fakeSearch struct{}

func (fakeSearch) API() string { return "fake" }

func hasSearch(req *fantasy.Request) bool {
	_, ok := fantasy.OptionFor[fakeSearch](req)
	return ok
}

func numbers(s string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}

func call(name string, args string) fantasy.Part {
	return fantasy.ToolCallPart(fantasy.ToolCall{Name: name, Input: jsontext.Value(args)})
}

// reply plays a model that follows the scenarios' instructions.
func reply(key string, n int, req *fantasy.Request) fantasytest.Turn {
	usage := fantasy.Usage{InputTokens: 50, OutputTokens: 5}
	text := func(s string) fantasytest.Turn {
		return fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart(s)}, Usage: usage}
	}
	last := req.Messages[len(req.Messages)-1]
	prompt := last.Text()
	hasFile := slices.ContainsFunc(last.Parts, func(p fantasy.Part) bool { return p.Kind == fantasy.PartFile })
	tools := map[string]bool{}
	for _, tl := range req.Tools {
		tools[tl.Name] = true
	}
	switch {
	case key == "invalid-key":
		return fantasytest.Turn{Err: &fantasy.Error{Kind: fantasy.ErrAuth, API: "fake", Status: 401, Message: "invalid key"}}
	case req.Model == "fake-nope":
		return fantasytest.Turn{Err: &fantasy.Error{Kind: fantasy.ErrNotFound, API: "fake", Status: 404, Message: "no such model"}}
	case hasSearch(req) && n == 0:
		// A cited answer: the Fake fills the Producer in at PartEnd.
		return fantasytest.Turn{Parts: []fantasy.Part{{Kind: fantasy.PartText, Text: "Tokyo has about 14 million residents [1].", Annotations: []fantasy.Annotation{{
			Type: "url_citation", URL: "https://example.com/tokyo", Title: "Tokyo population", Start: 27, End: 39,
			Raw: jsontext.Value(`{"type":"url_citation","url":"https://example.com/tokyo","title":"Tokyo population","start_index":27,"end_index":39}`),
		}}}}, Usage: usage}
	case last.Role == fantasy.RoleTool:
		var results []string
		for _, p := range last.Parts {
			results = append(results, fantasy.Message{Parts: p.ToolResult.Parts}.Text())
		}
		return text(strings.Join(results, " and "))
	case req.Output != nil:
		return text(`{"name":"Alice","age":30}`)
	case req.ToolChoice.Name == "save_note":
		return fantasytest.Turn{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{Name: "save_note", Input: jsontext.Value(`{"text":"1,2,3,4,5`), Invalid: true})},
			Finish: fantasy.FinishLength, Usage: fantasy.Usage{InputTokens: 50, OutputTokens: int64(req.MaxTokens)}}
	case hasFile:
		return text("star")
	case len(req.System) > 0 && req.System[0].Cache != nil:
		t := text("pineapple")
		t.Usage = fantasy.Usage{InputTokens: 4100, CacheWriteTokens: 4000, OutputTokens: 1}
		if n > 0 {
			t.Usage = fantasy.Usage{InputTokens: 4100, CacheReadTokens: 4000, OutputTokens: 1}
		}
		return t
	case tools["weather"]:
		return fantasytest.Turn{Parts: []fantasy.Part{call("weather", `{"location":"Florence, Italy"}`)}, Usage: usage}
	case tools["multiply"]:
		return fantasytest.Turn{Parts: []fantasy.Part{call("add", `{"a":2,"b":3}`), call("multiply", `{"a":2,"b":3}`)}, Usage: usage}
	case tools["add"] && req.Reasoning != nil:
		nums := numbers(prompt)
		if len(nums) == 1 { // "add 10 to that result": the result is the last answer
			for _, m := range slices.Backward(req.Messages[:len(req.Messages)-1]) {
				if prev := numbers(m.Text()); m.Role == fantasy.RoleAssistant && len(prev) > 0 {
					nums = []int{prev[len(prev)-1], nums[0]}
					break
				}
			}
		}
		think := fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "Use the add tool.", Signature: fmt.Appendf(nil, "sig-%d", n)}}
		return fantasytest.Turn{Parts: []fantasy.Part{think, call("add", fmt.Sprintf(`{"a":%d,"b":%d}`, nums[0], nums[1]))}, Usage: usage}
	case req.MaxTokens <= 8:
		t := text("The ocean is vast and")
		t.Finish, t.Usage.OutputTokens = fantasy.FinishLength, 8
		return t
	case slices.Contains(req.Stop, "7"):
		return text("1 2 3 4 5 6 ")
	case strings.Contains(prompt, "1 to 30"):
		var b strings.Builder
		for i := range 30 {
			fmt.Fprintf(&b, "%d ", i+1)
		}
		return text(strings.TrimSpace(b.String()))
	}
	return text("pineapple")
}

func TestConformanceRejectsTargets(t *testing.T) {
	newModel := func(string, http.RoundTripper) fantasy.Model { return &fantasytest.Fake{} }
	empty := t.TempDir()
	// The wording of a missing directory is the operating system's.
	_, statErr := os.Stat("testdata/casettes-typo")
	missingDir := statErr.Error()
	for want, tg := range map[string]Target{
		"unknown scenario \"web_search\"": {New: newModel, Direct: true, Skip: map[string]string{"web_search": "gone"}},
		"unknown scenario \"nope\"":       {New: newModel, Direct: true, OptIn: []string{"nope"}},
		"Target.New is nil":               {Direct: true},
		"exactly one of Target.Dir":       {New: newModel},
		"exactly one of Target.Dir ":      {New: newModel, Direct: true, Dir: empty},
		missingDir:                        {New: newModel, Dir: "testdata/casettes-typo", API: "fake", Model: "m"},
		"no cassettes in":                 {New: newModel, Dir: empty, API: "fake", Model: "m"},
		"Target.API is empty":             {New: newModel, Direct: true, Model: "m"},
		"Target.Model is empty":           {New: newModel, Direct: true, API: "fake"},
		"Kind is set without a Model":     {New: newModel, Direct: true, API: "fake", Model: "m", UnknownModel: UnknownModel{Kind: fantasy.ErrNotFound}},
		"Model is set without a Kind":     {New: newModel, Direct: true, API: "fake", Model: "m", UnknownModel: UnknownModel{Model: "x"}},
		"is not a ReasoningMode":          {New: newModel, Direct: true, API: "fake", Model: "m", Reasoning: ReasoningMode(9)},
	} {
		rec := &tb{TB: t}
		rec.run(func() { validate(rec, &tg, scenarios()) })
		if !rec.failed(strings.TrimSpace(want)) {
			t.Errorf("%s: failures %q", want, rec.errs)
		}
	}
	rec := &tb{TB: t}
	validate(rec, &Target{New: newModel, Direct: true, API: "fake", Model: "m", Skip: map[string]string{ScenarioCache: "n/a"}}, scenarios())
	if len(rec.errs) > 0 {
		t.Errorf("valid target: %q", rec.errs)
	}
}

// Scenarios a Target cannot run skip before anything records or replays,
// so they need no cassette.
func TestConformancePreconditionsNeedNoCassette(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "text.json"), []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	skip := map[string]string{}
	for _, sc := range scenarios() {
		if sc.optIn {
			continue // Conformance runs it only for a Target that lists it
		}
		if sc.skip == nil {
			skip[sc.name] = "not under test"
		}
	}
	// 3 scenarios with preconditions, plus the opt-in one.
	if len(skip) != len(scenarios())-4 {
		t.Fatalf("want 3 scenarios with preconditions, skip %v", skip)
	}
	Conformance(t, Target{Dir: dir, API: "fake", Model: "m", Skip: skip,
		New: func(string, http.RoundTripper) fantasy.Model { return &fantasytest.Fake{} }})
}
