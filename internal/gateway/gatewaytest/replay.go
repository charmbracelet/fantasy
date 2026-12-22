package gatewaytest

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/gateway"
)

// Target is the adapter under test.
type Target struct {
	// Gateway is the Producer gateway name; "" for plain chat completions.
	Gateway string
	// Dirs are cassette directories under testdata/cassettes.
	Dirs []string
	// New builds a client for baseURL over rt.
	New func(baseURL string, rt http.RoundTripper) fantasy.Model
	// Known explains expected request differences specific to the target.
	Known func(diff string) string
	// Header, when set, checks each sent request's headers.
	Header func(t testing.TB, h http.Header)
}

// Run replays every chat-completions cassette in tg.Dirs, streamed or not
// (a JSON reply to a streamed request is handled as one chunk).
func Run(t *testing.T, tg Target) {
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..", "..", "testdata", "cassettes")
	api := cmpOr(tg.Gateway, chatcompletions.API)
	var mu sync.Mutex
	known := map[string]int{}
	streams := 0
	for _, dir := range tg.Dirs {
		files, _ := filepath.Glob(filepath.Join(root, dir, "*", "*.json"))
		if len(files) == 0 {
			t.Fatalf("no cassettes in %s", dir)
		}
		for _, f := range files {
			is, err := cassette.Load(f)
			if err != nil {
				t.Fatal(err)
			}
			if len(is) == 0 || !strings.HasSuffix(is[0].Request.URL, chatcompletions.DefaultPath) {
				continue
			}
			name, _ := filepath.Rel(root, strings.TrimSuffix(f, ".json"))
			t.Run(name, func(t *testing.T) {
				rp := cassette.NewReplayer(is)
				var rt http.RoundTripper = rp
				if tg.Header != nil {
					rt = headerCheck{t, rp, tg.Header}
				}
				m := fantasytest.Check(t, api, tg.New(strings.TrimSuffix(is[0].Request.URL, chatcompletions.DefaultPath), rt))
				req, caching := FirstTurn(t, is[0].Request.Body)
				for n := range is {
					applyCache(req, caching)
					resp, err := fantasy.Collect(m.Stream(t.Context(), req))
					if err != nil {
						t.Fatalf("turn %d: %v", n, err)
					}
					Check(t, tg.Gateway, req.Model, resp, Oracle(t, is[n].Response.Body))
					for _, d := range DiffRequest(rp.Sent[n], []byte(is[n].Request.Body)) {
						why := knownDiff(d)
						if why == "" && tg.Known != nil {
							why = tg.Known(d)
						}
						if why == "" {
							t.Errorf("turn %d request: %s", n, d)
							continue
						}
						mu.Lock()
						known[why]++
						mu.Unlock()
					}
					mu.Lock()
					streams++
					mu.Unlock()
					if n+1 < len(is) {
						var next chatcompletions.Request
						if err := json.Unmarshal([]byte(is[n+1].Request.Body), &next); err != nil {
							t.Fatal(err)
						}
						req.Messages = append(req.Messages, resp.Message, toolResults(t, resp, &next))
					}
				}
			})
		}
	}
	t.Logf("replayed %d responses", streams)
	for _, why := range slices.Sorted(maps.Keys(known)) {
		t.Logf("known request difference x%d: %s", known[why], why)
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

type headerCheck struct {
	t     testing.TB
	rt    http.RoundTripper
	check func(testing.TB, http.Header)
}

func (h headerCheck) RoundTrip(r *http.Request) (*http.Response, error) {
	h.check(h.t, r.Header)
	return h.rt.RoundTrip(r)
}

// FirstTurn rebuilds the fantasy request v1 sent from the recorded body:
// system, first user message, tools, token limit and reasoning. caching
// reports whether v1 set Anthropic cache breakpoints.
func FirstTurn(t testing.TB, body string) (req *fantasy.Request, caching bool) {
	t.Helper()
	var w chatcompletions.Request
	if err := json.Unmarshal([]byte(body), &w); err != nil {
		t.Fatalf("decode recorded request: %v", err)
	}
	req = &fantasy.Request{Model: w.Model, MaxTokens: w.MaxTokens}
	opts := &chatcompletions.Options{}
	if w.MaxCompletionTokens > 0 {
		req.MaxTokens = w.MaxCompletionTokens
		opts.MaxCompletionTokens = true
	}
	req.Options = []fantasy.Option{opts}
	for _, m := range w.Messages {
		if m.Extra["cache_control"] != nil {
			caching = true
		}
		switch m.Role {
		case chatcompletions.RoleSystem:
			req.System = append(req.System, fantasy.TextPart(m.Content.String()))
			continue
		case chatcompletions.RoleUser:
			req.Messages = append(req.Messages, fantasy.User(m.Content.String()))
		}
		break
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
	efforts := map[string]fantasy.Effort{"minimal": fantasy.EffortMinimal, "low": fantasy.EffortLow, "medium": fantasy.EffortMedium, "high": fantasy.EffortHigh, "xhigh": fantasy.EffortXHigh}
	if w.ReasoningEffort != "" {
		req.Reasoning = &fantasy.ReasoningConfig{Effort: efforts[w.ReasoningEffort]}
	}
	if raw := w.Extra["reasoning"]; raw != nil {
		var r struct {
			Effort    string `json:"effort"`
			MaxTokens int    `json:"max_tokens"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		req.Reasoning = &fantasy.ReasoningConfig{Effort: efforts[r.Effort], Budget: r.MaxTokens}
	}
	return req, caching
}

// applyCache marks what v1's addAnthropicCaching did: the last system part
// and the last part of the last two messages.
func applyCache(req *fantasy.Request, caching bool) {
	for i := range req.System {
		req.System[i].Cache = nil
	}
	for i := range req.Messages {
		for j := range req.Messages[i].Parts {
			req.Messages[i].Parts[j].Cache = nil
		}
	}
	if !caching {
		return
	}
	hint := &fantasy.CacheHint{}
	if n := len(req.System); n > 0 {
		req.System[n-1].Cache = hint
	}
	for i := max(len(req.Messages)-2, 0); i < len(req.Messages); i++ {
		if ps := req.Messages[i].Parts; len(ps) > 0 {
			ps[len(ps)-1].Cache = hint
		}
	}
}

// toolResults answers the calls in resp with the results v1 sent next.
func toolResults(t testing.TB, resp *fantasy.Response, next *chatcompletions.Request) fantasy.Message {
	t.Helper()
	out := fantasy.Message{Role: fantasy.RoleTool}
	for _, c := range resp.Message.ToolCalls() {
		i := slices.IndexFunc(next.Messages, func(m chatcompletions.Message) bool {
			return m.Role == chatcompletions.RoleTool && m.ToolCallID == c.ID
		})
		if i < 0 {
			t.Fatalf("no recorded result for call %s", c.ID)
		}
		out.Parts = append(out.Parts, fantasy.ToolResultPart(fantasy.ToolResult{
			CallID: c.ID, Name: c.Name,
			Parts: []fantasy.Part{fantasy.TextPart(next.Messages[i].Content.String())},
		}))
	}
	return out
}

// Request difference kinds the gateway tests may classify as known.
const (
	DiffEncryptedDropped = "reasoning_details: replays encrypted reasoning v1 dropped"
	DiffTextDropped      = "reasoning_details: replays reasoning text v1 dropped"
	DiffTextHead         = "reasoning_details: replays the first reasoning delta v1 dropped"
	DiffShape            = "reasoning_details shape"
)

func knownDiff(d string) string {
	switch {
	case strings.Contains(d, ".strict: got <absent>, want false"):
		return "v1 always sends function.strict=false; we omit it unless Options.StrictTools is set"
	case strings.HasPrefix(d, "stream: got true, want <absent>"), strings.HasPrefix(d, "stream_options: got map[include_usage:true], want <absent>"):
		return "the recorded call was not streamed; v2 always streams and reads the JSON reply"
	case strings.HasSuffix(d, ".reasoning: got <absent>, want reasoning text"):
		return "v1 also sent Anthropic reasoning text as `reasoning`; reasoning_details carries it"
	}
	return ""
}

// DiffRequest compares the modeled and gateway fields of two bodies and
// returns one line per difference. reasoning_details are compared by
// their signatures and encrypted data, which must survive exactly.
func DiffRequest(got, want []byte) []string {
	var g, w object
	if err := json.Unmarshal(got, &g); err != nil {
		return []string{"ours does not decode: " + err.Error()}
	}
	if err := json.Unmarshal(want, &w); err != nil {
		return []string{"recorded does not decode: " + err.Error()}
	}
	var diffs []string
	var walk func(path string, a, b any)
	walk = func(path string, a, b any) {
		switch {
		case strings.HasSuffix(path, ".reasoning_details"):
			diffs = append(diffs, diffDetails(path, a, b)...)
			return
		case strings.HasPrefix(path, "messages[") && strings.HasSuffix(path, ".reasoning"):
			if a == nil && b != nil {
				diffs = append(diffs, path+": got <absent>, want reasoning text")
				return
			}
		}
		switch bv := b.(type) {
		case object:
			av, ok := a.(object)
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
			if !reflect.DeepEqual(a, b) {
				diffs = append(diffs, fmt.Sprintf("%s: got %v, want %v", path, short(a), short(b)))
			}
		}
	}
	for _, k := range []string{"model", "messages", "tools", "tool_choice", "max_tokens", "max_completion_tokens", "reasoning_effort", "stream", "stream_options", "reasoning", "usage", "provider", "providerOptions"} {
		walk(k, g[k], w[k])
	}
	return diffs
}

func diffDetails(path string, got, want any) []string {
	type view struct {
		crypto []string
		text   string
		shape  []string
	}
	see := func(v any) view {
		var out view
		list, _ := v.([]any)
		for _, x := range list {
			x, _ := x.(object)
			typ, format := str(x, "type"), str(x, "format")
			out.shape = append(out.shape, strings.TrimPrefix(typ, "reasoning.")+"/"+format)
			out.text += str(x, "text") + str(x, "summary")
			if s := str(x, "signature"); s != "" {
				out.crypto = append(out.crypto, "sig:"+s+"|"+str(x, "text")) // and the text it signs
			}
			if typ == gateway.TypeEncrypted && str(x, "data")+str(x, "id") == "" {
				continue // v1 sent empty Gemini elements
			}
			if typ == gateway.TypeEncrypted {
				out.crypto = append(out.crypto, "enc:"+str(x, "data")+"|"+str(x, "id"))
			}
		}
		return out
	}
	g, w := see(got), see(want)
	var diffs []string
	rest := g.crypto
	for _, c := range w.crypto {
		i := slices.Index(rest, c)
		if i < 0 {
			diffs = append(diffs, fmt.Sprintf("%s: lost %.80s", path, c))
			continue
		}
		rest = rest[i+1:]
	}
	if len(g.crypto) > len(w.crypto) && len(diffs) == 0 {
		diffs = append(diffs, fmt.Sprintf("%s (%v)", DiffEncryptedDropped, g.shape))
	}
	switch {
	case g.text == w.text:
	case w.text == "":
		diffs = append(diffs, fmt.Sprintf("%s (%v)", DiffTextDropped, g.shape))
	case strings.HasSuffix(g.text, w.text):
		diffs = append(diffs, fmt.Sprintf("%s (%v)", DiffTextHead, g.shape))
	default:
		diffs = append(diffs, fmt.Sprintf("%s: text got %.60q want %.60q", path, g.text, w.text))
	}
	if !slices.Equal(g.shape, w.shape) {
		diffs = append(diffs, fmt.Sprintf("%s: got %v want %v", DiffShape, g.shape, w.shape))
	}
	return diffs
}
