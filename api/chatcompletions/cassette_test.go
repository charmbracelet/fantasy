package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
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

// expected is what a recorded stream implies, computed from the raw body
// with generic JSON decoding so it shares no code with the decoder.
type expected struct {
	text, reasoning string
	calls           []expCall
	finish          fantasy.FinishReason
	usage           fantasy.Usage
	id, model       string
	rawUsage        map[string]any
}

type expCall struct{ id, name, args string }

// finishTable maps a recorded finish_reason to what fantasy should report.
// It is written out here, not read from the production mapper, so a wrong
// mapping there fails. Lower case: the decoder is case-insensitive.
var finishTable = map[string]fantasy.FinishReason{
	"stop":           fantasy.FinishStop,
	"end_turn":       fantasy.FinishStop,
	"length":         fantasy.FinishLength,
	"max_tokens":     fantasy.FinishLength,
	"tool_calls":     fantasy.FinishToolCalls,
	"tool_use":       fantasy.FinishToolCalls,
	"content_filter": fantasy.FinishContentFilter,
}

// oracle computes what a recorded reply implies. A streamed body is a
// series of "data:" chunks whose choices carry deltas; a plain reply is one
// JSON object whose choices carry messages.
func oracle(t *testing.T, body string, streamed bool) expected {
	t.Helper()
	var chunks []map[string]any
	if streamed {
		for line := range strings.SplitSeq(body, "\n") {
			data, ok := strings.CutPrefix(line, "data:")
			data = strings.TrimSpace(data)
			if !ok || !strings.HasPrefix(data, "{") {
				continue
			}
			var c map[string]any
			if err := json.Unmarshal([]byte(data), &c); err != nil {
				t.Fatalf("oracle: %v", err)
			}
			chunks = append(chunks, c)
		}
	} else {
		var c map[string]any
		if err := json.Unmarshal([]byte(body), &c); err != nil {
			t.Fatalf("oracle: %v", err)
		}
		chunks = append(chunks, c)
	}
	field := "delta"
	if !streamed {
		field = "message"
	}
	var e expected
	var finish string
	var usage map[string]any
	byIndex := map[float64]int{}
	for _, c := range chunks {
		if e.id == "" {
			e.id, _ = c["id"].(string)
			e.model, _ = c["model"].(string)
		}
		choices, _ := c["choices"].([]any)
		for _, ch := range choices {
			ch := ch.(map[string]any)
			if fr, _ := ch["finish_reason"].(string); fr != "" {
				finish = strings.ToLower(fr)
			}
			d, _ := ch[field].(map[string]any)
			for _, k := range []string{"reasoning_content", "reasoning", "reasoning_text"} {
				if s, _ := d[k].(string); s != "" {
					e.reasoning += s
					break
				}
			}
			if s, _ := d["content"].(string); s != "" {
				e.text += s
			}
			tcs, _ := d["tool_calls"].([]any)
			for pos, tc := range tcs {
				tc := tc.(map[string]any)
				idx := float64(pos) // a plain reply has no index
				if v, ok := tc["index"].(float64); ok {
					idx = v
				}
				fn, _ := tc["function"].(map[string]any)
				name, _ := fn["name"].(string)
				args, _ := fn["arguments"].(string)
				i, ok := byIndex[idx]
				if !ok {
					id, _ := tc["id"].(string)
					byIndex[idx] = len(e.calls)
					e.calls = append(e.calls, expCall{id: id, name: name, args: args})
					continue
				}
				e.calls[i].args += args
			}
		}
		if u, ok := c["usage"].(map[string]any); ok {
			usage = u
		}
	}
	if finish != "" {
		want, ok := finishTable[finish]
		if !ok {
			t.Fatalf("oracle: finish_reason %q is not in finishTable", finish)
		}
		e.finish = want
	}
	// Some servers say "stop" for a turn that ended in tool calls.
	if len(e.calls) > 0 && (finish == "" || finish == "stop") {
		e.finish = fantasy.FinishToolCalls
	}
	if usage != nil {
		e.rawUsage = usage
		e.usage = wantUsage(usage)
	}
	return e
}

// wantUsage reads the wire usage object directly. completion_tokens counts
// reasoning on most servers and excludes it on xAI, so the output count is
// total_tokens - prompt_tokens, which is right for both.
func wantUsage(u map[string]any) fantasy.Usage {
	num := func(m map[string]any, k string) int64 { f, _ := m[k].(float64); return int64(f) }
	pd, _ := u["prompt_tokens_details"].(map[string]any)
	cd, _ := u["completion_tokens_details"].(map[string]any)
	out := num(u, "completion_tokens")
	if total := num(u, "total_tokens"); total > 0 {
		out = total - num(u, "prompt_tokens")
	}
	cost, _ := u["cost"].(float64)
	return fantasy.Usage{
		InputTokens:      num(u, "prompt_tokens"),
		OutputTokens:     out,
		ReasoningTokens:  num(cd, "reasoning_tokens"),
		CacheReadTokens:  num(pd, "cached_tokens"),
		CacheWriteTokens: num(pd, "cache_write_tokens"),
		CostUSD:          cost,
	}
}

func check(t *testing.T, got *fantasy.Response, want expected) {
	t.Helper()
	var text, reasoning string
	var calls []expCall
	for i, p := range got.Message.Parts {
		switch p.Kind {
		case fantasy.PartText:
			text += p.Text
		case fantasy.PartReasoning:
			reasoning += p.Reasoning.Text
			if !strings.HasPrefix(p.Reasoning.Producer, "chatcompletions:") {
				t.Errorf("part %d producer %q", i, p.Reasoning.Producer)
			}
		case fantasy.PartToolCall:
			calls = append(calls, expCall{p.ToolCall.ID, p.ToolCall.Name, string(p.ToolCall.Input)})
		}
	}
	if text != want.text {
		t.Errorf("text:\n got %q\nwant %q", text, want.text)
	}
	if reasoning != want.reasoning {
		t.Errorf("reasoning:\n got %q\nwant %q", reasoning, want.reasoning)
	}
	if len(calls) != len(want.calls) {
		t.Fatalf("calls: got %v want %v", calls, want.calls)
	}
	for i := range calls {
		g, w := calls[i], want.calls[i]
		if g.id != w.id || g.name != w.name || !sameJSON(g.args, w.args) {
			t.Errorf("call %d: got %+v want %+v", i, g, w)
		}
	}
	if got.Finish != want.finish {
		t.Errorf("finish: got %v want %v", got.Finish, want.finish)
	}
	if got.Usage != want.usage {
		t.Errorf("usage: got %+v want %+v", got.Usage, want.usage)
	}
	// Invariants that hold whatever the server's accounting: input counts
	// the cached tokens, and output counts the reasoning.
	if u := got.Usage; want.rawUsage != nil {
		prompt, _ := want.rawUsage["prompt_tokens"].(float64)
		comp, _ := want.rawUsage["completion_tokens"].(float64)
		if u.InputTokens != int64(prompt) {
			t.Errorf("InputTokens %d != prompt_tokens %v", u.InputTokens, prompt)
		}
		if u.FreshInputTokens()+u.CacheReadTokens+u.CacheWriteTokens != u.InputTokens {
			t.Errorf("fresh %d + cache read %d + cache write %d != input %d", u.FreshInputTokens(), u.CacheReadTokens, u.CacheWriteTokens, u.InputTokens)
		}
		if u.OutputTokens < u.ReasoningTokens || u.OutputTokens < int64(comp) || u.OutputTokens > int64(comp)+u.ReasoningTokens {
			t.Errorf("output %d outside [max(completion_tokens %v, reasoning %d), completion + reasoning]", u.OutputTokens, comp, u.ReasoningTokens)
		}
	} else if !u.IsZero() {
		t.Errorf("usage %+v, but the recording has none", u)
	}
	if got.Info.ID != want.id || got.Info.Model != want.model {
		t.Errorf("info: got %q %q want %q %q", got.Info.ID, got.Info.Model, want.id, want.model)
	}
}

func sameJSON(a, b string) bool {
	if a == b {
		return true
	}
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// firstTurn rebuilds the fantasy request v1 sent from the recorded wire
// request, using the wire types' decoders.
func firstTurn(t *testing.T, body string) (*fantasy.Request, *Request) {
	t.Helper()
	var w Request
	if err := json.Unmarshal([]byte(body), &w); err != nil {
		t.Fatalf("decode recorded request: %v", err)
	}
	req := &fantasy.Request{Model: w.Model, MaxTokens: w.MaxTokens}
	opts := &Options{}
	if w.MaxCompletionTokens > 0 {
		req.MaxTokens = w.MaxCompletionTokens
		opts.MaxCompletionTokens = true
	}
	req.Options = []fantasy.Option{opts}
	for _, m := range w.Messages {
		switch m.Role {
		case RoleSystem:
			req.System = append(req.System, fantasy.TextPart(m.Content.String()))
		case RoleUser:
			req.Messages = append(req.Messages, fantasy.User(m.Content.String()))
		}
		if m.Role == RoleUser {
			break
		}
	}
	for _, tl := range w.Tools {
		req.Tools = append(req.Tools, fantasy.ToolSpec{Name: tl.Function.Name, Description: tl.Function.Description, Schema: tl.Function.Parameters})
	}
	switch {
	case w.ToolChoice.Function != "":
		req.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: w.ToolChoice.Function}
	case w.ToolChoice.Mode == "required":
		req.ToolChoice.Mode = fantasy.ToolRequired
	case w.ToolChoice.Mode == "none":
		req.ToolChoice.Mode = fantasy.ToolNone
	}
	if w.ReasoningEffort != "" {
		e := map[string]fantasy.Effort{"low": fantasy.EffortLow, "medium": fantasy.EffortMedium, "high": fantasy.EffortHigh}[w.ReasoningEffort]
		req.Reasoning = &fantasy.ReasoningConfig{Effort: e}
	}
	return req, &w
}

// toolResults answers the calls in resp with the results v1 sent next.
func toolResults(t *testing.T, resp *fantasy.Response, next *Request) fantasy.Message {
	t.Helper()
	out := fantasy.Message{Role: fantasy.RoleTool}
	for _, c := range resp.Message.ToolCalls() {
		i := slices.IndexFunc(next.Messages, func(m Message) bool { return m.Role == RoleTool && m.ToolCallID == c.ID })
		if i < 0 {
			t.Fatalf("no recorded result for call %s", c.ID)
		}
		out.Parts = append(out.Parts, fantasy.ToolResultPart(fantasy.ToolResult{CallID: c.ID, Name: c.Name,
			Parts: []fantasy.Part{fantasy.TextPart(next.Messages[i].Content.String())}}))
	}
	return out
}

// diffRequest compares the modeled fields of two request bodies and
// returns one line per difference.
func diffRequest(got, want []byte) []string {
	var g, w map[string]any
	if err := json.Unmarshal(got, &g); err != nil {
		return []string{"ours does not decode: " + err.Error()}
	}
	if err := json.Unmarshal(want, &w); err != nil {
		return []string{"recorded does not decode: " + err.Error()}
	}
	var diffs []string
	var walk func(path string, a, b any)
	walk = func(path string, a, b any) {
		switch bv := b.(type) {
		case map[string]any:
			av, ok := a.(map[string]any)
			if !ok {
				diffs = append(diffs, fmt.Sprintf("%s: got %v, want object", path, short(a)))
				return
			}
			keys := map[string]bool{}
			for k := range av {
				keys[k] = true
			}
			for k := range bv {
				keys[k] = true
			}
			for _, k := range slices.Sorted(maps.Keys(keys)) {
				walk(path+"."+k, av[k], bv[k])
			}
		case []any:
			av, ok := a.([]any)
			if !ok || len(av) != len(bv) {
				diffs = append(diffs, fmt.Sprintf("%s: got %v, want %v", path, short(a), short(b)))
				return
			}
			for i := range bv {
				walk(fmt.Sprintf("%s[%d]", path, i), av[i], bv[i])
			}
		default:
			as, _ := a.(string)
			bs, ok := b.(string)
			if ok && as != bs && strings.ReplaceAll(bs, "\n", "") == as {
				diffs = append(diffs, path+": text parts joined without newline")
				return
			}
			if !reflect.DeepEqual(a, b) {
				diffs = append(diffs, fmt.Sprintf("%s: got %v, want %v", path, short(a), short(b)))
			}
		}
	}
	for _, k := range []string{"model", "messages", "tools", "tool_choice", "max_tokens", "max_completion_tokens", "reasoning_effort", "stream", "stream_options"} {
		walk(k, g[k], w[k])
	}
	return diffs
}

func short(v any) string {
	s := fmt.Sprint(v)
	if v == nil {
		return "<absent>"
	}
	if len(s) > 60 {
		s = s[:57] + "..."
	}
	return s
}

// knownDiff classifies differences we expect from v1, keyed by a pattern
// in the diff path or value.
func knownDiff(d string) string {
	switch {
	case strings.Contains(d, ".strict: got <absent>, want false"):
		return "v1 always sends function.strict=false; we omit it unless Options.StrictTools is set"
	case strings.Contains(d, "reasoning_details"):
		return "OpenRouter reasoning_details replay belongs to the openrouter adapter"
	case strings.Contains(d, ".reasoning_content: got") && strings.Contains(d, "want <absent>"):
		return "we replay same-model reasoning as reasoning_content; v1's openrouter adapter used reasoning_details instead"
	case strings.HasSuffix(d, "text parts joined without newline"):
		return "v1 joined an assistant's text parts with \n; we concatenate them as streamed"
	}
	return ""
}

// Floors and pins for TestCassettes. A cassette that stops replaying, or a
// new class or count of request difference, must fail the test rather than
// shrink what it covers.
const (
	wantStreamedReplays = 89 // streamed interactions replayed
	wantPlainReplays    = 82 // non-streamed interactions replayed
)

// wantKnown is the exact number of request differences per suppression
// reason across all cassettes.
var wantKnown = map[string]int{
	"v1 always sends function.strict=false; we omit it unless Options.StrictTools is set":                         196,
	"OpenRouter reasoning_details replay belongs to the openrouter adapter":                                       16,
	"we replay same-model reasoning as reasoning_content; v1's openrouter adapter used reasoning_details instead": 12,
	"v1 joined an assistant's text parts with \n; we concatenate them as streamed":                                3,
}

func TestCassettes(t *testing.T) {
	var files []string
	for _, dir := range []string{"TestOpenAICompatibleCommon", "TestOpenAICompatibleThinking", "TestOpenAICommon", "TestOpenRouterCommon"} {
		f, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", dir, "*", "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f...)
	}
	if len(files) == 0 {
		t.Fatal("no cassettes")
	}
	known := map[string]int{}
	streamed, plain := 0, 0
	for _, f := range files {
		is, err := cassette.Load(f)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(strings.TrimPrefix(f, filepath.Join("..", "..", "testdata", "cassettes")+"/"), ".json")
		t.Run(name, func(t *testing.T) {
			if len(is) == 0 {
				t.Fatal("empty cassette")
			}
			// A skipped cassette would let the test pass while checking
			// nothing, so a cassette for another path is an error.
			for n, in := range is {
				if !strings.HasSuffix(in.Request.URL, DefaultPath) {
					t.Fatalf("interaction %d is for %s, not %s", n, in.Request.URL, DefaultPath)
				}
				if in.IsStream() != is[0].IsStream() {
					t.Fatalf("interaction %d mixes streamed and plain replies", n)
				}
			}
			isStream := is[0].IsStream()
			rp := cassette.NewReplayer(is)
			c := &Client{Transport: transport.Client{BaseURL: strings.TrimSuffix(is[0].Request.URL, DefaultPath), HTTP: &http.Client{Transport: rp}}}
			req, _ := firstTurn(t, is[0].Request.Body)
			for n := range is {
				// The client always asks for a stream; a server that ignores
				// that sends one JSON reply, which is what plain cassettes
				// hold, so both go through Stream.
				resp, err := fantasy.Collect(c.Stream(t.Context(), req))
				if err != nil {
					t.Fatalf("turn %d: %v", n, err)
				}
				if isStream {
					streamed++
				} else {
					plain++
				}
				check(t, resp, oracle(t, is[n].Response.Body, isStream))
				for _, d := range diffRequest(rp.Sent[n], []byte(is[n].Request.Body)) {
					if !isStream && (strings.HasPrefix(d, "stream:") || strings.HasPrefix(d, "stream_options")) {
						continue // v1 asked for a plain reply; we always stream
					}
					if why := knownDiff(d); why != "" {
						known[why]++
						continue
					}
					t.Errorf("turn %d request: %s", n, d)
				}
				if n+1 < len(is) {
					var next Request
					if err := json.Unmarshal([]byte(is[n+1].Request.Body), &next); err != nil {
						t.Fatal(err)
					}
					req.Messages = append(req.Messages, resp.Message, toolResults(t, resp, &next))
				}
			}
		})
	}
	if streamed < wantStreamedReplays {
		t.Errorf("replayed %d streamed interactions, want at least %d", streamed, wantStreamedReplays)
	}
	if plain < wantPlainReplays {
		t.Errorf("replayed %d plain interactions, want at least %d", plain, wantPlainReplays)
	}
	if !maps.Equal(known, wantKnown) {
		t.Errorf("suppressed request differences changed:\n got %v\nwant %v", known, wantKnown)
	}
}

// TestRequestRoundTrip decodes every recorded chat-completions request
// into the wire types and re-encodes it with the hand-written encoder.
func TestRequestRoundTrip(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "*", "*", "*.json"))
	n := 0
	for _, f := range files {
		is, err := cassette.Load(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, in := range is {
			if !strings.HasSuffix(in.Request.URL, DefaultPath) {
				continue
			}
			var r Request
			if err := json.Unmarshal([]byte(in.Request.Body), &r); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			out, err := appendRequest(nil, &r)
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			if !sameJSON(string(out), in.Request.Body) {
				t.Errorf("%s: round trip differs:\n got %s\nwant %s", f, out, in.Request.Body)
			}
			// The fast encoder must emit exactly what jsontext would.
			if canon, err := jsontext.AppendFormat(nil, out, jsontext.AllowDuplicateNames(true)); err != nil || !bytes.Equal(canon, out) {
				t.Errorf("%s: not canonical jsontext output: %v", f, err)
			}
			if bytes.Contains(out, []byte(`\u003c`)) {
				t.Errorf("%s: HTML escaped", f)
			}
			n++
		}
	}
	if n < 100 {
		t.Fatalf("only %d requests", n)
	}
	t.Logf("round-tripped %d requests", n)
}
