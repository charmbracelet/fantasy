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
	"sort"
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
}

type expCall struct{ id, name, args string }

func oracle(t *testing.T, body string) expected {
	t.Helper()
	var e expected
	var finish string
	byIndex := map[float64]int{}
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
		if e.id == "" {
			e.id, _ = c["id"].(string)
			e.model, _ = c["model"].(string)
		}
		choices, _ := c["choices"].([]any)
		for _, ch := range choices {
			ch := ch.(map[string]any)
			if fr, _ := ch["finish_reason"].(string); fr != "" {
				finish = fr
			}
			d, _ := ch["delta"].(map[string]any)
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
			for _, tc := range tcs {
				tc := tc.(map[string]any)
				idx := tc["index"].(float64)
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
			num := func(m map[string]any, k string) int64 { f, _ := m[k].(float64); return int64(f) }
			pd, _ := u["prompt_tokens_details"].(map[string]any)
			cd, _ := u["completion_tokens_details"].(map[string]any)
			p, comp, total, r := num(u, "prompt_tokens"), num(u, "completion_tokens"), num(u, "total_tokens"), num(cd, "reasoning_tokens")
			if r > 0 && (p+comp+r == total || r > comp) {
				comp += r // xAI reports reasoning outside completion_tokens
			}
			cost, _ := u["cost"].(float64)
			e.usage = e.usage.Merge(fantasy.Usage{InputTokens: p, OutputTokens: comp, ReasoningTokens: r,
				CacheReadTokens: num(pd, "cached_tokens"), CacheWriteTokens: num(pd, "cache_write_tokens"), CostUSD: cost})
		}
	}
	switch {
	case finish == "tool_calls" || (finish == "stop" || finish == "") && len(e.calls) > 0:
		e.finish = fantasy.FinishToolCalls
	case finish == "stop":
		e.finish = fantasy.FinishStop
	case finish == "length":
		e.finish = fantasy.FinishLength
	}
	return e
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

func TestCassettes(t *testing.T) {
	var files []string
	for _, dir := range []string{"TestOpenAICompatibleCommon", "TestOpenAICompatibleThinking", "TestOpenAICommon", "TestOpenRouterCommon"} {
		f, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", dir, "*", "*.json"))
		files = append(files, f...)
	}
	if len(files) == 0 {
		t.Fatal("no cassettes")
	}
	known := map[string]int{}
	streams := 0
	for _, f := range files {
		is, err := cassette.Load(f)
		if err != nil {
			t.Fatal(err)
		}
		if len(is) == 0 || !strings.HasSuffix(is[0].Request.URL, DefaultPath) {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(f, filepath.Join("..", "..", "testdata", "cassettes")+"/"), ".json")
		t.Run(name, func(t *testing.T) {
			if !is[0].IsStream() {
				// Non-streamed bodies exercise the Response type instead.
				for _, in := range is {
					var r Response
					if err := json.Unmarshal([]byte(in.Response.Body), &r); err != nil || len(r.Choices) == 0 || r.Usage == nil {
						t.Fatalf("decode Response: %v (%d choices)", err, len(r.Choices))
					}
				}
				return
			}
			rp := cassette.NewReplayer(is)
			c := &Client{Transport: transport.Client{BaseURL: strings.TrimSuffix(is[0].Request.URL, DefaultPath), HTTP: &http.Client{Transport: rp}}}
			req, _ := firstTurn(t, is[0].Request.Body)
			for n := range is {
				streams++
				resp, err := fantasy.Collect(c.Stream(t.Context(), req))
				if err != nil {
					t.Fatalf("turn %d: %v", n, err)
				}
				check(t, resp, oracle(t, is[n].Response.Body))
				for _, d := range diffRequest(rp.Sent[n], []byte(is[n].Request.Body)) {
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
	t.Logf("replayed %d streams", streams)
	whys := slices.Collect(maps.Keys(known))
	sort.Strings(whys)
	for _, why := range whys {
		t.Logf("known request difference x%d: %s", known[why], why)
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
