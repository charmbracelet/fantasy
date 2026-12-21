package conformance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/schema"
)

// scenario is one conformance check; name is also the cassette file name.
type scenario struct {
	name string
	run  func(e *env)
	// skip, when set, says why tg cannot run the scenario. It is checked
	// before anything records or replays, so a skip needs no cassette.
	skip func(tg *Target) string
	// optIn marks a scenario outside the default set, which Conformance
	// runs only for a Target that lists it in OptIn.
	optIn bool
}

func needsReasoning(tg *Target) string {
	if tg.Reasoning == ReasoningNone {
		return "the model does not return reasoning (Target.Reasoning is ReasoningNone)"
	}
	return ""
}

// needsWebSearch skips a scenario of a target with no WebSearch tool.
func needsWebSearch(tg *Target) string {
	if tg.WebSearch == nil {
		return "Target.WebSearch is not set"
	}
	return ""
}

func needsUnknownModel(tg *Target) string {
	if tg.UnknownModel == (UnknownModel{}) {
		return "Target.UnknownModel is not set"
	}
	return ""
}

// scenarios returns the conformance table. Prompts ask for exact words or
// numbers so assertions do not depend on the model's phrasing. The default
// set is fixed; a scenario outside it is opt-in.
func scenarios() []scenario {
	return []scenario{
		{name: ScenarioText, run: textScenario},
		{name: ScenarioStreaming, run: streamingScenario},
		{name: ScenarioTool, run: toolScenario},
		{name: ScenarioParallelTools, run: parallelToolsScenario},
		{name: ScenarioThinkingTool, run: thinkingToolScenario, skip: needsReasoning},
		{name: ScenarioThinkingPersist, run: thinkingPersistScenario, skip: needsReasoning},
		{name: ScenarioCache, run: cacheScenario},
		{name: ScenarioImage, run: imageScenario},
		{name: ScenarioStructuredOutput, run: structuredOutputScenario},
		{name: ScenarioStopSequences, run: stopScenario},
		{name: ScenarioMaxTokens, run: maxTokensScenario},
		{name: ScenarioMaxTokensTool, run: maxTokensToolScenario},
		{name: ScenarioErrorAuth, run: authErrorScenario},
		{name: ScenarioErrorUnknownModel, run: unknownModelScenario, skip: needsUnknownModel},
		{name: ScenarioCitations, run: citationsScenario, skip: needsWebSearch, optIn: true},
	}
}

func (e *env) generate(req *fantasy.Request) *fantasy.Response {
	e.T.Helper()
	r, err := fantasy.Generate(e.Context(), e.Model, req)
	if err != nil {
		e.T.Fatalf("generate: %v", err)
	}
	return r
}

// maxSteps guards live recordings against a runaway agent loop, which
// bills every step; no scenario needs more.
const maxSteps = 8

// run drives a to completion and returns its events.
func (e *env) run(a *agent.Agent, s *agent.State) []agent.Event {
	e.T.Helper()
	var evs []agent.Event
	for ev, err := range a.Run(e.Context(), s) {
		if err != nil {
			e.T.Fatalf("agent run: %v", err)
		}
		evs = append(evs, ev)
	}
	if steps := len(ofType[agent.StepDone](evs)); steps > maxSteps {
		e.T.Fatalf("agent ran more than %d steps", maxSteps)
	}
	return evs
}

func (e *env) agent(maxTokens int, system string, tools ...agent.Tool) *agent.Agent {
	a := &agent.Agent{Model: e.Model, Tools: tools, Request: e.Request(maxTokens)}
	if system != "" {
		a.Request.System = []fantasy.Part{fantasy.TextPart(system)}
	}
	return a
}

// parts yields every part of every message in msgs.
func parts(msgs []fantasy.Message) iter.Seq[fantasy.Part] {
	return func(yield func(fantasy.Part) bool) {
		for _, m := range msgs {
			for _, p := range m.Parts {
				if !yield(p) {
					return
				}
			}
		}
	}
}

// ofType returns the events of evs that are a T.
func ofType[T any](evs []agent.Event) []T {
	var out []T
	for _, ev := range evs {
		if t, ok := ev.(T); ok {
			out = append(out, t)
		}
	}
	return out
}

// counting returns t with its Run wrapped to call ran before each call.
// It counts runs; tools that are not Parallel run one at a time, so the
// count needs no lock.
func counting(t agent.Tool, ran func()) agent.Tool {
	run := t.Run
	t.Run = func(ctx context.Context, c fantasy.ToolCall) (agent.Result, error) {
		ran()
		return run(ctx, c)
	}
	return t
}

func contains(s, sub string) bool { return strings.Contains(strings.ToLower(s), strings.ToLower(sub)) }

func lastText(s *agent.State) string { return s.Messages[len(s.Messages)-1].Text() }

// walkJSON decodes body as JSON and calls visit for every string in it, at
// any depth: an object member's name (member is true), then its value. It
// returns the decoding error, so a caller fails on a body that is not JSON
// rather than passing silently.
func walkJSON(body []byte, visit func(s string, member bool)) error {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return err
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			visit(v, false)
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for k, x := range v {
				visit(k, true)
				walk(x)
			}
		}
	}
	walk(v)
	return nil
}

// sentHas reports whether a JSON request body holds a string containing s.
func sentHas(body []byte, s string) bool {
	hit := false
	if err := walkJSON(body, func(v string, member bool) {
		hit = hit || !member && strings.Contains(v, s)
	}); err != nil {
		return bytes.Contains(body, []byte(s))
	}
	return hit
}

func textScenario(e *env) {
	req := e.Request(64, fantasy.User("Reply with exactly the word: pineapple"))
	r := e.generate(&req)
	if !contains(r.Text(), "pineapple") || r.Finish != fantasy.FinishStop {
		e.T.Errorf("text %q finish %v", r.Text(), r.Finish)
	}
	if r.Usage.InputTokens == 0 || r.Usage.OutputTokens == 0 {
		e.T.Errorf("usage %+v", r.Usage)
	}
	texts := 0
	for p := range parts([]fantasy.Message{r.Message}) {
		switch {
		case p.Kind == fantasy.PartText:
			texts++
		case p.Kind != fantasy.PartReasoning || e.Target.Reasoning == ReasoningNone:
			e.T.Errorf("unexpected %v part", p.Kind)
		}
	}
	if texts != 1 {
		e.T.Errorf("%d text parts: %+v", texts, r.Message.Parts)
	}
}

func streamingScenario(e *env) {
	req := e.Request(256, fantasy.User("Count from 1 to 30, separated by single spaces. Output only the numbers."))
	var deltas []string
	var acc fantasy.Accumulator
	for ev, err := range e.Model.Stream(e.Context(), &req) {
		if err != nil {
			e.T.Fatal(err)
		}
		if ev.Kind == fantasy.EventTextDelta {
			deltas = append(deltas, ev.Delta)
		}
		acc.Add(ev)
	}
	r := acc.Response()
	if len(deltas) < 2 {
		e.T.Errorf("got %d text deltas, want a stream", len(deltas))
	}
	if strings.Join(deltas, "") != r.Text() || !strings.Contains(r.Text(), "30") || r.Finish != fantasy.FinishStop {
		e.T.Errorf("text %q finish %v", r.Text(), r.Finish)
	}
}

type weatherIn struct {
	Location string `json:"location" description:"the city"`
}

func weatherTool(ran *int) agent.Tool {
	return counting(agent.NewTool("weather", "Get the current weather for a city.", func(_ context.Context, in weatherIn) (string, error) {
		return "40 C and sunny", nil
	}), func() { *ran++ })
}

func toolScenario(e *env) {
	var ran int
	a := e.agent(1024, "You are a helpful assistant. Use the weather tool for weather questions.", weatherTool(&ran))
	s := &agent.State{Messages: []fantasy.Message{fantasy.User("What's the weather in Florence, Italy?")}}
	evs := e.run(a, s)
	ds := ofType[agent.ToolDone](evs)
	if ran != 1 || len(ds) != 1 || ds[0].Call.Name != "weather" || ds[0].Call.Invalid || ds[0].Result.IsError {
		e.T.Fatalf("ran %d, done %+v", ran, ds)
	}
	var in weatherIn
	if err := json.Unmarshal(ds[0].Call.Input, &in); err != nil || !contains(in.Location, "Florence") {
		e.T.Errorf("input %s (%v)", ds[0].Call.Input, err)
	}
	if calls := e.Calls(); len(calls) != 2 {
		e.T.Errorf("%d model calls, want 2", len(calls))
	}
	if first := s.Messages[1]; first.Role != fantasy.RoleAssistant || len(first.ToolCalls()) != 1 {
		e.T.Errorf("first reply %+v", first)
	}
	if s.Messages[2].Role != fantasy.RoleTool {
		e.T.Errorf("message 2 role %v, want tool", s.Messages[2].Role)
	}
	if got := lastText(s); !strings.Contains(got, "40") {
		e.T.Errorf("answer %q", got)
	}
	if s.Usage.InputTokens == 0 || s.Usage.OutputTokens == 0 {
		e.T.Errorf("usage %+v", s.Usage)
	}
	// The tool result goes back under the call's ID, and on the wire.
	reqs := e.Requests()
	if len(reqs) < 2 || !hasToolResult(reqs[1].Messages, ds[0].Call.ID, "40 C and sunny") {
		e.T.Errorf("second request lacks the tool result")
	}
	if w := e.wire("the tool result is sent"); len(w) >= 2 && (!bytes.Contains(w[1], []byte(strconv.Quote(ds[0].Call.ID))) || !bytes.Contains(w[1], []byte("40 C and sunny"))) {
		e.T.Errorf("second request body lacks the tool result")
	}
}

type calcIn struct {
	A int `json:"a" description:"first number"`
	B int `json:"b" description:"second number"`
}

func calcTools(ran map[string]int) []agent.Tool {
	op := func(name, desc string, f func(a, b int) int) agent.Tool {
		return counting(agent.NewTool(name, desc, func(_ context.Context, in calcIn) (string, error) {
			return strconv.Itoa(f(in.A, in.B)), nil
		}), func() { ran[name]++ })
	}
	return []agent.Tool{
		op("add", "Add two integers.", func(a, b int) int { return a + b }),
		op("multiply", "Multiply two integers.", func(a, b int) int { return a * b }),
	}
}

func parallelToolsScenario(e *env) {
	ran := map[string]int{}
	a := e.agent(1024, "You are a calculator. Always call both the add and multiply tools in the same response, in parallel, before answering.", calcTools(ran)...)
	s := &agent.State{Messages: []fantasy.Message{fantasy.User("Add and multiply the numbers 2 and 3.")}}
	e.run(a, s)
	calls := s.Messages[1].ToolCalls()
	if len(calls) < 2 || ran["add"] == 0 || ran["multiply"] == 0 {
		e.T.Fatalf("first reply made %d calls, ran %v", len(calls), ran)
	}
	tm := s.Messages[2]
	if tm.Role != fantasy.RoleTool || len(tm.Parts) != len(calls) {
		e.T.Fatalf("tool message %+v for %d calls", tm, len(calls))
	}
	for i, p := range tm.Parts {
		if p.ToolResult.CallID != calls[i].ID {
			e.T.Errorf("result %d answers %q, want %q", i, p.ToolResult.CallID, calls[i].ID)
		}
	}
	if got := lastText(s); !strings.Contains(got, "5") || !strings.Contains(got, "6") {
		e.T.Errorf("answer %q", got)
	}
}

func (e *env) thinkingAgent(ran map[string]int) *agent.Agent {
	a := e.agent(4096, "Use the add tool for every addition. Answer with just the number.", calcTools(ran)[0])
	// Budget drives Messages; Effort drives APIs without budgets.
	a.Request.Reasoning = &fantasy.ReasoningConfig{Budget: 1024, Effort: fantasy.EffortLow}
	return a
}

// replayable returns what must come back on the wire for the reasoning in
// msgs: signatures for signed reasoning, the text otherwise.
func (e *env) replayable(msgs []fantasy.Message) []string {
	var out []string
	for p := range parts(msgs) {
		if p.Kind != fantasy.PartReasoning {
			continue
		}
		switch r := p.Reasoning; {
		case e.Target.Reasoning == ReasoningSigned && len(r.Signature) > 0:
			out = append(out, string(r.Signature))
		case e.Target.Reasoning == ReasoningSignedBinary && len(r.Signature) > 0:
			out = append(out, base64.StdEncoding.EncodeToString(r.Signature))
		case e.Target.Reasoning == ReasoningText && strings.TrimSpace(r.Text) != "":
			out = append(out, strings.TrimSpace(r.Text))
		}
	}
	return out
}

func (e *env) thinkThenAdd(question, want string) *agent.State {
	e.T.Helper()
	ran := map[string]int{}
	s := &agent.State{Messages: []fantasy.Message{fantasy.User(question)}}
	e.run(e.thinkingAgent(ran), s)
	if ran["add"] == 0 || !strings.Contains(lastText(s), want) {
		e.T.Fatalf("ran %v, answer %q", ran, lastText(s))
	}
	var reasoned bool
	for p := range parts(s.Messages[1:2]) {
		reasoned = reasoned || p.Kind == fantasy.PartReasoning
	}
	if !reasoned {
		e.T.Fatalf("first reply has no reasoning part: %+v", s.Messages[1])
	}
	// The reasoning goes back verbatim on the step after the tool.
	if reqs := e.Requests(); len(reqs) < 2 || !carriesReasoning(reqs[1].Messages, s.Messages[1:2]) {
		e.T.Errorf("second request does not carry the first reply's reasoning")
	}
	sigs := e.replayable(s.Messages[1:2])
	if len(sigs) == 0 {
		if e.Target.Reasoning == ReasoningSigned || e.Target.Reasoning == ReasoningSignedBinary {
			e.T.Fatalf("first reply has no signed reasoning: %+v", s.Messages[1])
		}
		// Text reasoning may be blank on easy steps; nothing to replay.
		e.T.Logf("first reply's reasoning is blank")
		return s
	}
	if w := e.wire("the reasoning is replayed"); len(w) >= 2 && !sentHas(w[1], sigs[0]) {
		e.T.Errorf("second request body does not replay the reasoning")
	}
	return s
}

func thinkingToolScenario(e *env) {
	s := e.thinkThenAdd("What is 2 + 3?", "5")
	if s.Usage.OutputTokens == 0 {
		e.T.Errorf("usage %+v", s.Usage)
	}
}

func thinkingPersistScenario(e *env) {
	s := e.thinkThenAdd("What is 7 + 8?", "15")
	b, err := json.Marshal(s)
	if err != nil {
		e.T.Fatal(err)
	}
	var reloaded agent.State
	if err := json.Unmarshal(b, &reloaded); err != nil {
		e.T.Fatal(err)
	}
	if again, _ := json.Marshal(&reloaded); !bytes.Equal(again, b) {
		e.T.Errorf("state does not round-trip through JSON")
	}
	history := slices.Clone(reloaded.Messages)
	sigs := e.replayable(history)
	reloaded.Messages = append(reloaded.Messages, fantasy.User("Now add 10 to that result."))
	n := len(e.Requests())
	ran := map[string]int{}
	e.run(e.thinkingAgent(ran), &reloaded)
	if got := lastText(&reloaded); !strings.Contains(got, "25") {
		e.T.Errorf("follow-up %q", got)
	}
	if reqs := e.Requests(); len(reqs) <= n || !carriesReasoning(reqs[n].Messages, history) {
		e.T.Errorf("follow-up request does not carry the persisted reasoning")
	}
	if len(sigs) == 0 {
		return
	}
	if w := e.wire("the persisted reasoning is replayed"); len(w) > n && !sentHas(w[n], sigs[0]) {
		e.T.Errorf("follow-up request body does not replay the persisted reasoning")
	}
}

// cachePrompt is a deterministic system prompt above every Claude model's
// minimum cacheable length (4096 tokens for Haiku 4.5).
func cachePrompt() string {
	colors := [...]string{"red", "orange", "yellow", "green", "blue", "indigo", "violet", "teal"}
	var b strings.Builder
	b.WriteString("You are a terse assistant. The reference table below is background only.\n")
	for i := range 400 {
		fmt.Fprintf(&b, "Entry %d: the code %04d maps to the color %s and the number %d.\n", i, i*7%10000, colors[i%len(colors)], i*13)
	}
	return b.String()
}

func cacheScenario(e *env) {
	req := e.Request(16, fantasy.User("Reply with exactly the word: pineapple"))
	req.System = []fantasy.Part{{Kind: fantasy.PartText, Text: cachePrompt(), Cache: &fantasy.CacheHint{}}}
	req.Tools = []fantasy.ToolSpec{calcTools(map[string]int{})[0].Spec()}
	req.Tools[0].Cache = &fantasy.CacheHint{}
	r1 := e.generate(&req)
	r2 := e.generate(&req)
	for i, r := range []*fantasy.Response{r1, r2} {
		u := r.Usage
		if u.InputTokens < u.CacheReadTokens+u.CacheWriteTokens {
			e.T.Errorf("call %d: input %d does not include cache tokens %+v", i, u.InputTokens, u)
		}
	}
	reported := r1.Usage.CacheReadTokens+r1.Usage.CacheWriteTokens+r2.Usage.CacheReadTokens > 0
	if !reported {
		if e.Target.ReportsCache {
			e.T.Errorf("no cache usage reported: %+v then %+v", r1.Usage, r2.Usage)
		} else {
			e.T.Logf("cache usage not reported: %+v", r2.Usage)
		}
		return
	}
	// The prompt is far above every cache's minimum, so the second call
	// reads most of it, and at least what the first call wrote.
	if u := r2.Usage; u.CacheReadTokens*2 < u.InputTokens || u.CacheReadTokens < r1.Usage.CacheWriteTokens {
		e.T.Errorf("cache usage %+v then %+v; want the second call to read the prefix", r1.Usage, u)
	}
}

func imageScenario(e *env) {
	req := e.Request(32, fantasy.Message{Role: fantasy.RoleUser, Parts: []fantasy.Part{
		fantasy.FilePart("image/png", wishPNG),
		fantasy.TextPart("What shape is the yellow object in this image? Answer with one lowercase word."),
	}})
	if r := e.generate(&req); !contains(r.Text(), "star") {
		e.T.Errorf("answer %q", r.Text())
	}
}

type person struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

func structuredOutputScenario(e *env) {
	req := e.Request(256, fantasy.User("Make up a person named Alice who is 30 years old."))
	req.Output = &fantasy.OutputSchema{Name: "person", Schema: schema.For[person]()}
	r, err := fantasy.Generate(e.Context(), e.Model, &req)
	if fantasy.KindOf(err) == fantasy.ErrInvalidRequest {
		e.T.Skipf("the API rejects structured output: %v", err)
	}
	if err != nil {
		e.T.Fatal(err)
	}
	var p person
	if err := json.Unmarshal([]byte(strings.TrimSpace(r.Text())), &p, json.RejectUnknownMembers(true)); err != nil || !strings.HasPrefix(p.Name, "Alice") || p.Age != 30 { // small models add a surname
		e.T.Errorf("output %q: %+v (%v)", r.Text(), p, err)
	}
}

func stopScenario(e *env) {
	req := e.Request(128, fantasy.User("Count from 1 to 10, separated by single spaces. Output only the numbers."))
	req.Stop = []string{"7"}
	r := e.generate(&req)
	// Counting either way to 10 passes 7, so the stop sequence must cut it.
	if got := r.Text(); strings.TrimSpace(got) == "" || strings.Contains(got, "7") || strings.Contains(got, "10") || r.Finish != fantasy.FinishStop {
		e.T.Errorf("text %q finish %v", got, r.Finish)
	}
}

func maxTokensScenario(e *env) {
	req := e.Request(8, fantasy.User("Write a 300 word essay about the ocean."))
	req.MaxTokens = 8 // truncation is the point: no MinTokens floor
	r := e.generate(&req)
	if r.Finish != fantasy.FinishLength || len(r.Message.Parts) == 0 || r.Usage.OutputTokens > 8 {
		e.T.Errorf("finish %v text %q usage %+v", r.Finish, r.Text(), r.Usage)
	}
}

type noteIn struct {
	Text string `json:"text" description:"the note"`
}

func maxTokensToolScenario(e *env) {
	ran := 0
	note := agent.NewTool("save_note", "Save a note.", func(_ context.Context, in noteIn) (string, error) {
		ran++
		return "saved", nil
	})
	a := e.agent(40, "", note)
	a.Request.MaxTokens = 40 // no MinTokens floor
	a.Request.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "save_note"}
	s := &agent.State{Messages: []fantasy.Message{fantasy.User("Save a note whose text is every number from 1 to 200, separated by commas.")}}
	evs := e.run(a, s)
	var rd agent.ResponseDone
	if r := ofType[agent.ResponseDone](evs); len(r) > 0 {
		rd = r[0]
	}
	if rd.Response == nil || rd.Response.Finish != fantasy.FinishLength {
		e.T.Fatalf("response %+v, want a length finish", rd.Response)
	}
	if ran != 0 || len(rd.Rejected) != 1 || len(rd.Calls) != 0 || !errors.Is(rd.Rejected[0].Err, agent.ErrTruncated) {
		e.T.Fatalf("ran %d, calls %v, rejected %+v", ran, rd.Calls, rd.Rejected)
	}
	// A cut-off call must say so itself, not only through Finish: Anthropic
	// sends no partial input and never closes the block, which must not
	// surface as a valid {} call. Input is the partial text as a string.
	if c := rd.Rejected[0].Call; !c.Invalid || c.Input.Kind() != '"' {
		e.T.Errorf("truncated call: invalid=%v input %s, want invalid with a JSON string", c.Invalid, c.Input)
	}
	last := s.Messages[len(s.Messages)-1]
	if last.Role != fantasy.RoleTool || !last.Parts[0].ToolResult.IsError || len(s.Pending) != 0 {
		e.T.Errorf("history ends with %+v, pending %v", last, s.Pending)
	}
	if len(e.Calls()) != 1 {
		e.T.Errorf("%d model calls, want 1: the run must stop after a truncated step", len(e.Calls()))
	}
}

func authErrorScenario(e *env) {
	req := e.Request(8, fantasy.User("hi"))
	_, err := fantasy.Generate(e.Context(), e.Client("invalid-key"), &req)
	fe, ok := errors.AsType[*fantasy.Error](err)
	if !ok || fe.Kind != fantasy.ErrAuth || fe.Status/100 != 4 || fe.Message == "" {
		e.T.Fatalf("got %#v", err)
	}
}

func unknownModelScenario(e *env) {
	um := e.Target.UnknownModel
	req := e.Request(8, fantasy.User("hi"))
	req.Model = um.Model
	_, err := fantasy.Generate(e.Context(), e.Model, &req)
	if k := fantasy.KindOf(err); k != um.Kind {
		e.T.Fatalf("kind %v, want %v: %v", k, um.Kind, err)
	}
	if fe, _ := errors.AsType[*fantasy.Error](err); fe.Message == "" {
		e.T.Errorf("error without a message: %#v", fe)
	}
}

// hasToolResult reports whether msgs answer call id with text.
func hasToolResult(msgs []fantasy.Message, id, text string) bool {
	for p := range parts(msgs) {
		if r := p.ToolResult; p.Kind == fantasy.PartToolResult && r != nil && r.CallID == id && strings.Contains(fantasy.Message{Parts: r.Parts}.Text(), text) {
			return true
		}
	}
	return false
}

// carriesReasoning reports whether msgs hold every reasoning part of
// want, unchanged.
func carriesReasoning(msgs, want []fantasy.Message) bool {
	return carries(reasoningOf(msgs), reasoningOf(want))
}

// reasoningOf collects the reasoning parts' payloads.
func reasoningOf(msgs []fantasy.Message) (out []*fantasy.Reasoning) {
	for p := range parts(msgs) {
		if p.Kind == fantasy.PartReasoning {
			out = append(out, p.Reasoning)
		}
	}
	return out
}

// carriesAnnotations reports whether msgs hold every annotation of want,
// unchanged.
func carriesAnnotations(msgs []fantasy.Message, want []fantasy.Annotation) bool {
	return carries(annotationsOf(msgs), want)
}

// annotationsOf collects every part's annotations.
func annotationsOf(msgs []fantasy.Message) (out []fantasy.Annotation) {
	for p := range parts(msgs) {
		out = append(out, p.Annotations...)
	}
	return out
}

// carries reports whether have holds every item of want, unchanged.
func carries[T any](have, want []T) bool {
	for _, w := range want {
		if !slices.ContainsFunc(have, func(h T) bool { return reflect.DeepEqual(h, w) }) {
			return false
		}
	}
	return true
}

// citationsScenario asks a web-searching model one question that needs a
// source, and checks that the reply's text part carries annotations the
// model made, and that the history built from it goes back without them.
func citationsScenario(e *env) {
	req := e.Request(512, fantasy.User("Use web search once to find the current population of Tokyo. Answer in one sentence and cite your source."))
	e.Target.WebSearch(&req)
	r := e.generate(&req)
	var want []fantasy.Annotation
	for _, p := range r.Message.Parts {
		want = append(want, p.Annotations...)
	}
	if len(want) == 0 {
		e.T.Fatalf("no annotations on the reply: %+v", r.Message)
	}
	// Check has already verified each annotation's Type, Raw and Producer.
	// The typed fields agree with the Raw object, read with
	// a JSON package rather than the decoder that filled them.
	for i, a := range want {
		if a.Type == "" || !a.Raw.IsValid() {
			e.T.Errorf("annotation %d is incomplete: %+v", i, a)
			continue
		}
		var raw struct {
			Type  string `json:"type"`
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(a.Raw, &raw); err != nil {
			e.T.Errorf("annotation %d Raw %s is not an object: %v", i, a.Raw, err)
			continue
		}
		if raw.Type != a.Type || raw.URL != a.URL || raw.Title != "" && raw.Title != a.Title {
			e.T.Errorf("annotation %d typed %+v differs from Raw %s", i, a, a.Raw)
		}
	}

	// The reply goes back in the history with its annotations, at the
	// fantasy level, and never on the wire.
	history := append([]fantasy.Message{req.Messages[0], r.Message}, fantasy.User("Thanks. Which city was that? Reply with one word."))
	follow := e.Request(64, history...)
	e.generate(&follow)
	reqs := e.Requests()
	if len(reqs) < 2 {
		e.T.Fatalf("%d requests, want a follow-up", len(reqs))
	}
	if !carriesAnnotations(reqs[len(reqs)-1].Messages, want) {
		e.T.Errorf("the follow-up request does not hold the reply's annotations")
	}
	if w := e.wire("annotations are not sent"); len(w) >= 2 {
		for i, b := range w {
			names, err := memberNames(b, "citations", "annotations")
			if err != nil {
				e.T.Errorf("request %d: %v", i, err)
			}
			if len(names) > 0 {
				e.T.Errorf("request %d carries %v", i, names)
			}
		}
	}
}

// memberNames decodes body as JSON and returns which of names it finds
// as an object member, at any depth. A body that is not JSON it can walk
// is an error, which the caller reports rather than passing silently.
func memberNames(body []byte, names ...string) ([]string, error) {
	var found []string
	if err := walkJSON(body, func(s string, member bool) {
		if member && slices.Contains(names, s) {
			found = append(found, s)
		}
	}); err != nil {
		return nil, fmt.Errorf("request body is not JSON: %w", err)
	}
	return found, nil
}
