package messages

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/transport"
)

// expected is what a recorded response says the model returned, parsed
// without this package's decoder.
type expected struct {
	parts  []fantasy.Part
	finish string
	usage  fantasy.Usage
	id     string
	model  string
}

type wireUsage struct {
	In  int64 `json:"input_tokens"`
	CW  int64 `json:"cache_creation_input_tokens"`
	CR  int64 `json:"cache_read_input_tokens"`
	Out int64 `json:"output_tokens"`
}

type wireBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	Thinking  string         `json:"thinking"`
	Signature string         `json:"signature"`
	Data      string         `json:"data"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Input     jsontext.Value `json:"input"`
	Raw       jsontext.Value `json:"-"`
	// Citations are a text block's, each as recorded (replies only).
	Citations []jsontext.Value `json:"citations"`
}

// parseBlock decodes a recorded block and keeps its JSON.
func parseBlock(t *testing.T, v jsontext.Value) wireBlock {
	var b wireBlock
	if err := json.Unmarshal(v, &b); err != nil {
		t.Fatal(err)
	}
	b.Raw = v
	return b
}

// wantAnnotation is a recorded citation as fantasy.Annotation must
// report it: the portable members typed under their recorded names, the
// recorded bytes as Raw, and no location for a web search result. It is
// written from the API's documented shapes, not from the decoder.
func wantAnnotation(t *testing.T, raw jsontext.Value, producer string) fantasy.Annotation {
	t.Helper()
	var c struct {
		Type          string `json:"type"`
		URL           string `json:"url"`
		Title         string `json:"title"`
		DocumentTitle string `json:"document_title"`
		CitedText     string `json:"cited_text"`
	}
	var m map[string]jsontext.Value
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	a := fantasy.Annotation{Producer: producer, Type: c.Type, URL: c.URL, CitedText: c.CitedText, Start: -1, End: -1, Raw: raw}
	if c.Title != "" {
		a.Title = c.Title
	} else {
		a.Title = c.DocumentTitle
	}
	at := func(name string) (int, bool) {
		v, ok := m[name]
		if !ok {
			return 0, false
		}
		var n int
		if err := json.Unmarshal(v, &n); err != nil {
			t.Fatalf("citation %s is %s: %v", name, v, err)
		}
		return n, true
	}
	for _, s := range []string{"start_char_index", "start_char", "start_page_number", "start_block_index"} {
		if n, ok := at(s); ok {
			a.Start = n
		}
	}
	for _, s := range []string{"end_char_index", "end_char", "end_page_number", "end_block_index"} {
		if n, ok := at(s); ok {
			a.End = n
		}
	}
	return a
}

func toParts(t *testing.T, blocks []wireBlock, producer string) []fantasy.Part {
	var parts []fantasy.Part
	for _, b := range blocks {
		switch b.Type {
		case "text":
			p := fantasy.TextPart(b.Text)
			for _, c := range b.Citations {
				p.Annotations = append(p.Annotations, wantAnnotation(t, c, producer))
			}
			parts = append(parts, p)
		case "thinking":
			parts = append(parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: b.Thinking, Signature: []byte(b.Signature), Producer: producer}})
		case "redacted_thinking":
			parts = append(parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Encrypted: []byte(b.Data), Producer: producer}})
		case "tool_use":
			parts = append(parts, fantasy.ToolCallPart(fantasy.ToolCall{ID: b.ID, Name: b.Name, Input: b.Input}))
		default:
			parts = append(parts, fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: b.Type, Data: b.Raw}})
		}
	}
	return parts
}

// expectFrom parses a recorded response; producer is what parts made by
// the requested model must carry.
func expectFrom(t *testing.T, in *cassette.Interaction, producer string) expected {
	t.Helper()
	var e expected
	var u wireUsage
	var blocks []wireBlock
	if !in.IsStream() {
		var r struct {
			ID         string           `json:"id"`
			Model      string           `json:"model"`
			Content    []jsontext.Value `json:"content"`
			StopReason string           `json:"stop_reason"`
			Usage      wireUsage        `json:"usage"`
		}
		if err := json.Unmarshal(in.ResponseBody(), &r); err != nil {
			t.Fatal(err)
		}
		e.id, e.model, e.finish, u = r.ID, r.Model, r.StopReason, r.Usage
		for _, v := range r.Content {
			blocks = append(blocks, parseBlock(t, v))
		}
	} else {
		inputs := map[int]*strings.Builder{}
		for chunk := range strings.SplitSeq(string(in.ResponseBody()), "\n\n") {
			_, data, ok := strings.Cut(chunk, "data: ")
			if !ok {
				continue
			}
			var ev struct {
				Type    string `json:"type"`
				Index   int    `json:"index"`
				Message struct {
					ID    string    `json:"id"`
					Model string    `json:"model"`
					Usage wireUsage `json:"usage"`
				} `json:"message"`
				ContentBlock jsontext.Value `json:"content_block"`
				Delta        struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					Signature   string `json:"signature"`
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
					// Citation is what a citations_delta adds to its block.
					Citation jsontext.Value `json:"citation"`
				} `json:"delta"`
				Usage wireUsage `json:"usage"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatalf("%v: %s", err, data)
			}
			switch ev.Type {
			case "message_start":
				e.id, e.model = ev.Message.ID, ev.Message.Model
				u.In, u.CW, u.CR = ev.Message.Usage.In, ev.Message.Usage.CW, ev.Message.Usage.CR
			case "content_block_start":
				// A text block may open with citations already on it.
				blocks = append(blocks, parseBlock(t, ev.ContentBlock))
				inputs[ev.Index] = &strings.Builder{}
			case "content_block_delta":
				b := &blocks[ev.Index]
				b.Text += ev.Delta.Text
				b.Thinking += ev.Delta.Thinking
				b.Signature += ev.Delta.Signature
				inputs[ev.Index].WriteString(ev.Delta.PartialJSON)
				// A null citation adds nothing, as the stream does.
				if k := ev.Delta.Citation.Kind(); k != 0 && k != 'n' {
					b.Citations = append(b.Citations, ev.Delta.Citation)
				}
			case "message_delta":
				// message_delta usage is cumulative; with server tools its
				// input count covers every sampling pass, not just the first.
				e.finish = ev.Delta.StopReason
				u.Out = ev.Usage.Out
				if ev.Usage.In != 0 {
					u.In = ev.Usage.In
				}
				if ev.Usage.CW != 0 {
					u.CW = ev.Usage.CW
				}
				if ev.Usage.CR != 0 {
					u.CR = ev.Usage.CR
				}
			}
		}
		for i := range blocks {
			in := inputs[i].String()
			switch blocks[i].Type {
			case "tool_use":
				blocks[i].Input = jsontext.Value(in)
			case "server_tool_use":
				var m map[string]any
				json.Unmarshal(blocks[i].Raw, &m)
				var input any
				if err := json.Unmarshal([]byte(in), &input); err != nil {
					t.Fatal(err)
				}
				m["input"] = input
				blocks[i].Raw, _ = json.Marshal(m)
			}
		}
	}
	e.parts = toParts(t, blocks, producer)
	e.usage = fantasy.Usage{InputTokens: u.In + u.CW + u.CR, CacheReadTokens: u.CR, CacheWriteTokens: u.CW, OutputTokens: u.Out}
	return e
}

// recorded is the first request of a cassette, from which the test builds
// the equivalent fantasy.Request.
type recorded struct {
	Model     string `json:"model"`
	MaxTokens int    `json:"max_tokens"`
	System    []struct {
		Text string `json:"text"`
	} `json:"system"`
	Messages []struct {
		Content []struct {
			Text    string `json:"text"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Type        string         `json:"type"`
		Name        string         `json:"name"`
		Description string         `json:"description"`
		InputSchema jsontext.Value `json:"input_schema"`
	} `json:"tools"`
	Thinking *struct {
		BudgetTokens int `json:"budget_tokens"`
	} `json:"thinking"`
}

// toolResults returns the tool result texts that the next recorded
// request sent, in order.
func toolResults(t *testing.T, body string) []string {
	var r recorded
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	var out []string
	last := r.Messages[len(r.Messages)-1]
	for _, c := range last.Content {
		for _, cc := range c.Content {
			out = append(out, cc.Text)
		}
	}
	return out
}

// finishTable is what each recorded stop_reason must map to, written out
// so that a wrong mapping in the decoder fails instead of agreeing with
// itself. A stop_reason missing here fails the test.
var finishTable = map[string]fantasy.FinishReason{
	"end_turn":      fantasy.FinishStop,
	"stop_sequence": fantasy.FinishStop,
	"tool_use":      fantasy.FinishToolCalls,
	"max_tokens":    fantasy.FinishLength,
	"refusal":       fantasy.FinishContentFilter,
}

func compareEvents(t *testing.T, got *fantasy.Response, want expected) {
	t.Helper()
	if got.Info.ID != want.id || got.Info.Model != want.model {
		t.Errorf("info = %q %q, want %q %q", got.Info.ID, got.Info.Model, want.id, want.model)
	}
	wantFinish, ok := finishTable[want.finish]
	if !ok {
		t.Fatalf("recorded stop_reason %q is not in finishTable", want.finish)
	}
	if got.Finish != wantFinish {
		t.Errorf("finish = %v, want %v (stop_reason %s)", got.Finish, wantFinish, want.finish)
	}
	if got.Usage != want.usage {
		t.Errorf("usage = %+v, want %+v", got.Usage, want.usage)
	}
	if len(got.Message.Parts) != len(want.parts) {
		t.Fatalf("got %d parts, want %d", len(got.Message.Parts), len(want.parts))
	}
	for i, g := range got.Message.Parts {
		w := want.parts[i]
		if g.Kind == fantasy.PartProvider && w.Kind == fantasy.PartProvider {
			if !semanticEqual(t, g.Provider.Data, w.Provider.Data) {
				t.Errorf("part %d data %s, want %s", i, g.Provider.Data, w.Provider.Data)
			}
			g.Provider = &fantasy.ProviderBlock{Producer: g.Provider.Producer, Type: g.Provider.Type}
			w.Provider = &fantasy.ProviderBlock{Producer: w.Provider.Producer, Type: w.Provider.Type}
		}
		if g.Kind == fantasy.PartToolCall && w.Kind == fantasy.PartToolCall {
			if !semanticEqual(t, g.ToolCall.Input, w.ToolCall.Input) {
				t.Errorf("part %d input %s, want %s", i, g.ToolCall.Input, w.ToolCall.Input)
			}
			g.ToolCall = &fantasy.ToolCall{ID: g.ToolCall.ID, Name: g.ToolCall.Name}
			w.ToolCall = &fantasy.ToolCall{ID: w.ToolCall.ID, Name: w.ToolCall.Name}
		}
		if !reflect.DeepEqual(g, w) {
			t.Errorf("part %d:\n got %s\nwant %s", i, mustJSON(g), mustJSON(w))
		}
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func semanticEqual(t *testing.T, a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return string(a) == string(b)
	}
	return reflect.DeepEqual(x, y)
}

// bodyDiff lists the differences between two JSON documents by path.
// Recorded tool_choice carries disable_parallel_tool_use:false, which we
// omit as the API default; that difference is normalized away.
func bodyDiff(t *testing.T, got, want []byte) []string {
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("sent body: %v", err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatal(err)
	}
	if tc, ok := w.(map[string]any)["tool_choice"].(map[string]any); ok && tc["disable_parallel_tool_use"] == false {
		delete(tc, "disable_parallel_tool_use")
	}
	// Provider blocks replay verbatim, so they keep the response's
	// "caller", which v1 dropped; the API accepts it (SDK block params).
	for _, m := range g.(map[string]any)["messages"].([]any) {
		for _, b := range m.(map[string]any)["content"].([]any) {
			if bm := b.(map[string]any); bm["type"] != "tool_use" {
				delete(bm, "caller")
			}
		}
	}
	var diffs []string
	var walk func(path string, a, b any)
	walk = func(path string, a, b any) {
		switch bv := b.(type) {
		case map[string]any:
			av, ok := a.(map[string]any)
			if !ok {
				diffs = append(diffs, fmt.Sprintf("%s: got %v, want object", path, a))
				return
			}
			for _, k := range slices.Sorted(func(yield func(string) bool) {
				seen := map[string]bool{}
				for k := range av {
					seen[k] = true
				}
				for k := range bv {
					seen[k] = true
				}
				for k := range seen {
					if !yield(k) {
						return
					}
				}
			}) {
				walk(path+"."+k, av[k], bv[k])
			}
		case []any:
			av, ok := a.([]any)
			if !ok || len(av) != len(bv) {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want %s", path, mustJSON(a), mustJSON(b)))
				return
			}
			for i := range bv {
				walk(fmt.Sprintf("%s[%d]", path, i), av[i], bv[i])
			}
		default:
			if !reflect.DeepEqual(a, b) {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want %s", path, mustJSON(a), mustJSON(b)))
			}
		}
	}
	walk("$", g, w)
	return diffs
}

func TestCassettes(t *testing.T) {
	nested, _ := filepath.Glob("../../testdata/cassettes/TestAnthropic*/*/*.json")
	flat, _ := filepath.Glob("../../testdata/cassettes/TestAnthropic*/*.json")
	n := 0
	for _, f := range append(nested, flat...) {
		suite := filepath.Base(filepath.Dir(f))
		if !strings.HasPrefix(suite, "TestAnthropic") {
			suite = filepath.Base(filepath.Dir(filepath.Dir(f)))
		}
		switch suite {
		case "TestAnthropicCommon", "TestAnthropicCommonWithCacheControl", "TestAnthropicThinking",
			"TestAnthropicThinkingWithCacheControl", "TestAnthropicWebSearch":
		default:
			continue // computer use and object generation are out of scope
		}
		n++
		name := suite + "/" + strings.TrimSuffix(filepath.Base(f), ".json")
		t.Run(name, func(t *testing.T) {
			replayCassette(t, f, strings.HasSuffix(suite, "WithCacheControl"))
		})
	}
	if n != 18 {
		t.Fatalf("ran %d cassettes, want 18", n)
	}
}

func replayCassette(t *testing.T, path string, cache bool) {
	is, err := cassette.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	rp := cassette.NewReplayer(is)
	var paths []string
	var headers []http.Header
	c := &Client{Transport: transport.Client{
		BaseURL: DefaultBaseURL,
		HTTP:    &http.Client{Transport: headerSpy{rp, &headers}},
		Auth:    transport.Header("x-api-key", "test"),
	}}
	stream := is[0].IsStream()
	c.Adapter.Prepare = func(_ context.Context, c *Call) error {
		c.Request.Stream = stream // the non-streaming cassettes exercise the JSON path
		paths = append(paths, c.Path)
		return nil
	}

	var first recorded
	if err := json.Unmarshal([]byte(is[0].Request.Body), &first); err != nil {
		t.Fatal(err)
	}
	req := &fantasy.Request{Model: first.Model, MaxTokens: first.MaxTokens}
	for _, s := range first.System {
		req.System = append(req.System, fantasy.TextPart(s.Text))
	}
	opts := &Options{}
	for _, tl := range first.Tools {
		if tl.Type != "" { // server tools, e.g. web_search_20250305
			opts.Tools = append(opts.Tools, Tool{Type: tl.Type, Name: tl.Name})
			continue
		}
		req.Tools = append(req.Tools, fantasy.ToolSpec{Name: tl.Name, Description: tl.Description, Schema: tl.InputSchema})
	}
	req.Options = []fantasy.Option{opts}
	if first.Thinking != nil {
		req.Reasoning = &fantasy.ReasoningConfig{Budget: first.Thinking.BudgetTokens}
	}
	msgs := []fantasy.Message{fantasy.User(first.Messages[0].Content[0].Text)}

	for turn := range is {
		in := &is[turn]
		req.Messages = msgs
		if cache {
			markCache(req)
		}
		resp, err := fantasy.Generate(t.Context(), c, req)
		if err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		compareEvents(t, resp, expectFrom(t, in, fantasy.ProducerOf(API, first.Model)))
		for _, d := range bodyDiff(t, rp.Sent[turn], []byte(in.Request.Body)) {
			t.Errorf("turn %d body diff %s", turn, d)
		}
		if h := headers[turn]; h.Get("Anthropic-Version") != Version || h.Get("X-Api-Key") != "test" {
			t.Errorf("headers %v", h)
		}
		msgs = append(msgs, resp.Message)
		if turn+1 >= len(is) {
			continue
		}
		calls := resp.Message.ToolCalls()
		results := toolResults(t, is[turn+1].Request.Body)
		if len(calls) == 0 {
			// The recording's next turn is a new user question.
			msgs = append(msgs, fantasy.User(nextUser(t, is[turn+1].Request.Body)))
			continue
		}
		tm := fantasy.Message{Role: fantasy.RoleTool}
		for i, call := range calls {
			tm.Parts = append(tm.Parts, fantasy.ToolResultPart(fantasy.ToolResult{CallID: call.ID, Name: call.Name, Parts: []fantasy.Part{fantasy.TextPart(results[i])}}))
		}
		msgs = append(msgs, tm)
	}
}

// nextUser returns the text of the last user message in a recorded body.
func nextUser(t *testing.T, body string) string {
	var r recorded
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	return r.Messages[len(r.Messages)-1].Content[0].Text
}

// markCache puts breakpoints where v1's cache-control tests did: the system
// prompt and the last part of the last two messages.
func markCache(req *fantasy.Request) {
	hint := &fantasy.CacheHint{}
	req.System = slices.Clone(req.System)
	for i := range req.System {
		req.System[i].Cache = hint
	}
	msgs := slices.Clone(req.Messages)
	for i := range msgs {
		msgs[i].Parts = slices.Clone(msgs[i].Parts)
		for j := range msgs[i].Parts {
			msgs[i].Parts[j].Cache = nil
		}
	}
	for i := max(0, len(msgs)-2); i < len(msgs); i++ {
		if m := &msgs[i]; len(m.Parts) > 0 {
			m.Parts[len(m.Parts)-1].Cache = hint
		}
	}
	req.Messages = msgs
}

type headerSpy struct {
	rt http.RoundTripper
	h  *[]http.Header
}

func (s headerSpy) RoundTrip(r *http.Request) (*http.Response, error) {
	*s.h = append(*s.h, r.Header.Clone())
	return s.rt.RoundTrip(r)
}
