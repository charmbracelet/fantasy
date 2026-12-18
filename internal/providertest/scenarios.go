package providertest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/schema"
)

// Scenario is one conformance check. Name is also the cassette file name.
type Scenario struct {
	Name string
	Run  func(e *Env)
}

// Scenarios returns the conformance table. Prompts ask for exact words or
// numbers so assertions do not depend on the model's phrasing.
func Scenarios() []Scenario {
	return []Scenario{
		{"text", textScenario},
		{"streaming", streamingScenario},
		{"tool", toolScenario},
		{"parallel_tools", parallelToolsScenario},
		{"thinking_tool", thinkingToolScenario},
		{"thinking_persist", thinkingPersistScenario},
		{"cache", cacheScenario},
		{"image", imageScenario},
		{"structured_output", structuredOutputScenario},
		{"stop_sequences", stopScenario},
		{"max_tokens", maxTokensScenario},
		{"max_tokens_tool", maxTokensToolScenario},
		{"error_auth", authErrorScenario},
		{"error_unknown_model", unknownModelScenario},
		{"web_search", webSearchScenario},
	}
}

func (e *Env) generate(req *fantasy.Request) *fantasy.Response {
	e.T.Helper()
	r, err := fantasy.Generate(e.Context(), e.Model, req)
	if err != nil {
		e.T.Fatalf("generate: %v", err)
	}
	return r
}

// maxSteps bounds every agent run. The agent has no step limit, and a
// forced tool choice the model satisfies forces the next step too: one
// such run looped for 15 minutes against a live gateway.
const maxSteps = 8

// run drives a to completion and returns its events.
func (e *Env) run(a *agent.Agent, s *agent.State) []agent.Event {
	e.T.Helper()
	var evs []agent.Event
	steps := 0
	for ev, err := range a.Run(e.Context(), s) {
		if err != nil {
			e.T.Fatalf("agent run: %v", err)
		}
		evs = append(evs, ev)
		if _, ok := ev.(agent.StepDone); ok {
			if steps++; steps == maxSteps {
				e.T.Fatalf("agent still running after %d steps", steps)
			}
		}
	}
	return evs
}

func (e *Env) agent(maxTokens int, system string, tools ...agent.Tool) *agent.Agent {
	a := &agent.Agent{Model: e.Model, Tools: tools, Request: fantasy.Request{Model: e.Target.Model, MaxTokens: max(maxTokens, e.Target.MinTokens)}}
	if system != "" {
		a.Request.System = []fantasy.Part{fantasy.TextPart(system)}
	}
	return a
}

func contains(s, sub string) bool { return strings.Contains(strings.ToLower(s), strings.ToLower(sub)) }

func lastText(s *agent.State) string { return s.Messages[len(s.Messages)-1].Text() }

// sentHas reports whether a JSON request body holds a string containing s.
func sentHas(body []byte, s string) bool {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return bytes.Contains(body, []byte(s))
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case string:
			return strings.Contains(v, s)
		case []any:
			for _, x := range v {
				if walk(x) {
					return true
				}
			}
		case map[string]any:
			for _, x := range v {
				if walk(x) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

func done(evs []agent.Event) []agent.ToolDone {
	var out []agent.ToolDone
	for _, ev := range evs {
		if d, ok := ev.(agent.ToolDone); ok {
			out = append(out, d)
		}
	}
	return out
}

func textScenario(e *Env) {
	req := e.Request(64, fantasy.User("Reply with exactly the word: pineapple"))
	r := e.generate(&req)
	if !contains(r.Text(), "pineapple") || r.Finish != fantasy.FinishStop {
		e.T.Errorf("text %q finish %v", r.Text(), r.Finish)
	}
	if r.Usage.InputTokens == 0 || r.Usage.OutputTokens == 0 {
		e.T.Errorf("usage %+v", r.Usage)
	}
	if r.Info.ID == "" || r.Info.Model == "" {
		e.T.Errorf("info %+v", r.Info)
	}
	texts := 0
	for _, p := range r.Message.Parts {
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

func streamingScenario(e *Env) {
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
	return agent.NewTool("weather", "Get the current weather for a city.", func(_ context.Context, in weatherIn) (string, error) {
		*ran++
		return "40 C and sunny", nil
	})
}

func toolScenario(e *Env) {
	var ran int
	a := e.agent(1024, "You are a helpful assistant. Use the weather tool for weather questions.", weatherTool(&ran))
	s := &agent.State{Messages: []fantasy.Message{fantasy.User("What's the weather in Florence, Italy?")}}
	evs := e.run(a, s)
	ds := done(evs)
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
	// The tool result goes back on the wire under the call's ID.
	sent := e.Sent()
	if len(sent) < 2 || !bytes.Contains(sent[1], []byte(strconv.Quote(ds[0].Call.ID))) || !bytes.Contains(sent[1], []byte("40 C and sunny")) {
		e.T.Errorf("second request lacks the tool result")
	}
}

type calcIn struct {
	A int `json:"a" description:"first number"`
	B int `json:"b" description:"second number"`
}

func calcTools(ran map[string]int) []agent.Tool {
	op := func(name, desc string, f func(a, b int) int) agent.Tool {
		t := agent.NewTool(name, desc, func(_ context.Context, in calcIn) (string, error) {
			return strconv.Itoa(f(in.A, in.B)), nil
		})
		run := t.Run
		t.Run = func(ctx context.Context, c fantasy.ToolCall) (agent.Result, error) {
			ran[name]++ // tools are not Parallel, so calls run one at a time
			return run(ctx, c)
		}
		return t
	}
	return []agent.Tool{
		op("add", "Add two integers.", func(a, b int) int { return a + b }),
		op("multiply", "Multiply two integers.", func(a, b int) int { return a * b }),
	}
}

func parallelToolsScenario(e *Env) {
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

func (e *Env) thinkingAgent(ran map[string]int) *agent.Agent {
	a := e.agent(4096, "Use the add tool for every addition. Answer with just the number.", calcTools(ran)[0])
	// Budget drives Messages; Effort drives APIs without budgets.
	a.Request.Reasoning = &fantasy.ReasoningConfig{Budget: 1024, Effort: fantasy.EffortLow}
	return a
}

// replayable returns what must come back on the wire for the reasoning in
// msgs: signatures for signed reasoning, the text otherwise.
func (e *Env) replayable(msgs []fantasy.Message) []string {
	var out []string
	for _, m := range msgs {
		for _, p := range m.Parts {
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
	}
	return out
}

func (e *Env) thinkThenAdd(question, want string) *agent.State {
	e.T.Helper()
	if e.Target.Reasoning == ReasoningNone {
		e.T.Skip("the model does not return reasoning")
	}
	ran := map[string]int{}
	s := &agent.State{Messages: []fantasy.Message{fantasy.User(question)}}
	e.run(e.thinkingAgent(ran), s)
	if ran["add"] == 0 || !strings.Contains(lastText(s), want) {
		e.T.Fatalf("ran %v, answer %q", ran, lastText(s))
	}
	if !slices.ContainsFunc(s.Messages[1].Parts, func(p fantasy.Part) bool { return p.Kind == fantasy.PartReasoning }) {
		e.T.Fatalf("first reply has no reasoning part: %+v", s.Messages[1])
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
	// The reasoning goes back verbatim on the step after the tool.
	sent := e.Sent()
	if len(sent) < 2 || !sentHas(sent[1], sigs[0]) {
		e.T.Errorf("second request does not replay the reasoning")
	}
	return s
}

func thinkingToolScenario(e *Env) {
	s := e.thinkThenAdd("What is 2 + 3?", "5")
	if s.Usage.OutputTokens == 0 {
		e.T.Errorf("usage %+v", s.Usage)
	}
}

func thinkingPersistScenario(e *Env) {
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
	sigs := e.replayable(reloaded.Messages)
	reloaded.Messages = append(reloaded.Messages, fantasy.User("Now add 10 to that result."))
	n := len(e.Sent())
	ran := map[string]int{}
	e.run(e.thinkingAgent(ran), &reloaded)
	if got := lastText(&reloaded); !strings.Contains(got, "25") {
		e.T.Errorf("follow-up %q", got)
	}
	if sent := e.Sent(); len(sent) <= n || len(sigs) > 0 && !sentHas(sent[n], sigs[0]) {
		e.T.Errorf("follow-up request does not replay the persisted reasoning")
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

func cacheScenario(e *Env) {
	req := e.Request(16, fantasy.User("Reply with exactly the word: pineapple"))
	req.System = []fantasy.Part{{Kind: fantasy.PartText, Text: cachePrompt(), Cache: &fantasy.CacheHint{}}}
	req.Tools = []fantasy.ToolSpec{calcTools(map[string]int{})[0].Spec()}
	req.Tools[0].Cache = &fantasy.CacheHint{}
	r1 := e.generate(&req)
	r2 := e.generate(&req)
	for i, b := range e.Sent() {
		if !e.Target.ExplicitCache {
			break
		}
		var w struct {
			System []struct {
				CacheControl jsontext.Value `json:"cache_control"`
			} `json:"system"`
			Tools []struct {
				CacheControl jsontext.Value `json:"cache_control"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(b, &w); err != nil || len(w.System) == 0 || len(w.Tools) == 0 ||
			w.System[len(w.System)-1].CacheControl == nil || w.Tools[len(w.Tools)-1].CacheControl == nil {
			e.T.Errorf("request %d lacks cache_control on system and tools (%v)", i, err)
		}
	}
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
	if !e.Target.ExplicitCache {
		// Implicit caches (OpenAI-style) report only reads, of most of the prompt.
		if r2.Usage.CacheReadTokens*2 < r2.Usage.InputTokens {
			e.T.Errorf("second call read %d of %d input tokens from cache", r2.Usage.CacheReadTokens, r2.Usage.InputTokens)
		}
		return
	}
	if r1.Usage.CacheWriteTokens+r1.Usage.CacheReadTokens < 4096 || r2.Usage.CacheReadTokens < 4096 {
		e.T.Errorf("cache usage %+v then %+v; want a write (or read) then a read of the prefix", r1.Usage, r2.Usage)
	}
}

func imageScenario(e *Env) {
	img, err := os.ReadFile(filepath.Join(moduleRoot(e.T), "internal", "providertest", "testdata", "wish.png"))
	if err != nil {
		e.T.Fatal(err)
	}
	req := e.Request(32, fantasy.Message{Role: fantasy.RoleUser, Parts: []fantasy.Part{
		fantasy.FilePart("image/png", img),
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

func structuredOutputScenario(e *Env) {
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
	if sent := e.Sent()[0]; !bytes.Contains(sent, []byte(`"json_schema"`)) && !bytes.Contains(sent, []byte(`"responseJsonSchema"`)) {
		e.T.Errorf("request lacks the output schema")
	}
}

func stopScenario(e *Env) {
	req := e.Request(128, fantasy.User("Count from 1 to 10, separated by single spaces. Output only the numbers."))
	req.Stop = []string{"7"}
	r := e.generate(&req)
	// Counting either way to 10 passes 7, so the stop sequence must cut it.
	if got := r.Text(); strings.TrimSpace(got) == "" || strings.Contains(got, "7") || strings.Contains(got, "10") || r.Finish != fantasy.FinishStop {
		e.T.Errorf("text %q finish %v", got, r.Finish)
	}
}

func maxTokensScenario(e *Env) {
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

func maxTokensToolScenario(e *Env) {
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
	for _, ev := range evs {
		if r, ok := ev.(agent.ResponseDone); ok {
			rd = r
		}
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

func authErrorScenario(e *Env) {
	req := e.Request(8, fantasy.User("hi"))
	_, err := fantasy.Generate(e.Context(), e.Client("invalid-key"), &req)
	fe, ok := errors.AsType[*fantasy.Error](err)
	if !ok || fe.Kind != fantasy.ErrAuth || fe.Status/100 != 4 || fe.Message == "" {
		e.T.Fatalf("got %#v", err)
	}
}

func unknownModelScenario(e *Env) {
	req := e.Request(8, fantasy.User("hi"))
	req.Model = e.Target.UnknownModel
	_, err := fantasy.Generate(e.Context(), e.Model, &req)
	if k := fantasy.KindOf(err); k != e.Target.UnknownModelKind {
		e.T.Fatalf("kind %v, want %v: %v", k, e.Target.UnknownModelKind, err)
	}
	if fe, _ := errors.AsType[*fantasy.Error](err); fe.Message == "" {
		e.T.Errorf("error without a message: %#v", fe)
	}
}

func webSearchScenario(e *Env) {
	if len(e.Target.WebSearch) == 0 {
		e.T.Skip("no server-side web search")
	}
	a := e.agent(1024, "")
	a.Request.Options = e.Target.WebSearch
	s := &agent.State{Messages: []fantasy.Message{fantasy.User("Use web search once to find which city is the capital of Japan. Then answer with just the city name.")}}
	for _, ev := range e.run(a, s) {
		if _, ok := ev.(agent.ToolCall); ok {
			e.T.Errorf("the agent saw a server-side call: %+v", ev)
		}
	}
	types := map[string]int{}
	var raw []jsontext.Value
	for _, p := range s.Messages[1].Parts {
		if p.Kind == fantasy.PartProvider {
			types[p.Provider.Type]++
			raw = append(raw, p.Provider.Data)
		}
	}
	if types["server_tool_use"] == 0 || types["web_search_tool_result"] == 0 {
		e.T.Fatalf("provider parts %v", types)
	}
	if !contains(lastText(s), "Tokyo") {
		e.T.Errorf("answer %q", lastText(s))
	}
	s.Messages = append(s.Messages, fantasy.User("Which city was that? Reply with one word."))
	n := len(e.Sent())
	e.run(a, s)
	if !contains(lastText(s), "Tokyo") {
		e.T.Errorf("turn 2 answer %q", lastText(s))
	}
	// Provider blocks go back verbatim on the next turn.
	sent := e.Sent()
	if len(sent) <= n {
		e.T.Fatal("no second request")
	}
	var w struct {
		Messages []struct {
			Content []jsontext.Value `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(sent[n], &w); err != nil || len(w.Messages) < 2 {
		e.T.Fatalf("turn 2 request: %v", err)
	}
	var replayed []jsontext.Value
	for _, c := range w.Messages[1].Content {
		var b struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(c, &b)
		if types[b.Type] > 0 {
			replayed = append(replayed, c)
		}
	}
	if len(replayed) != len(raw) {
		e.T.Fatalf("replayed %d provider blocks, want %d", len(replayed), len(raw))
	}
	for i := range raw {
		if !sameJSON(replayed[i], raw[i]) {
			e.T.Errorf("provider block %d changed on replay:\n got %.300s\nwant %.300s", i, replayed[i], raw[i])
		}
	}
}
