package chatcompletions

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// rdMember decodes a test member "rd" (a JSON array of fantasy.Reasoning)
// into Delta.ReasoningParts, the way a gateway adapter's hook does.
func rdMember(in any, name, value []byte) error {
	dl, ok := in.(*Delta)
	if !ok || string(name) != "rd" {
		return nil
	}
	if string(value) == `"boom"` {
		return errors.New("boom")
	}
	var rs []fantasy.Reasoning
	if err := json.Unmarshal(value, &rs); err != nil {
		return err
	}
	dl.ReasoningParts = append(dl.ReasoningParts, rs...)
	return nil
}

func hooked(body string) ([]item, *fantasy.Response, error) {
	var items []item
	resp, err := fantasy.Collect(func(yield func(fantasy.Event, error) bool) {
		s := newStream("m", nil, func(ev fantasy.Event, err error) bool {
			items = append(items, item{ev, err})
			return yield(ev, err)
		}, false)
		s.dec.Member = rdMember
		s.run(sse.NewReader(strings.NewReader(body)), nil, nil)
	})
	return items, resp, err
}

func TestReasoningParts(t *testing.T) {
	body := sseBody(
		`{"choices":[],"created":0,"id":"","model":"","prompt_filter_results":[{"prompt_index":0}]}`,
		`{"id":"c","model":"m","choices":[{"index":0,"delta":{"rd":[{"text":"a","producer":"x"}]}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"reasoning":"ignored","rd":[{"text":"b","producer":"x"},{"signature":"U0lH","id":"r1","producer":"x"}]}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"content":"hi"}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"rd":[{"text":"c","producer":"y"}]}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"rd":[{"text":"d","producer":"z"}]}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"t1","function":{"name":"f","arguments":"{}"}}]}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"rd":[{"encrypted":"RQ==","producer":"y"}]}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"reasoning":"plain"},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5,"cost":0.0125}}`,
		"[DONE]")
	items, resp, err := hooked(body)
	if err != nil {
		t.Fatal(err)
	}
	checkContract(t, items)
	if resp.Info.ID != "c" || resp.Info.Model != "m" {
		t.Errorf("info %+v: the Azure preamble must not start the stream", resp.Info)
	}
	type got struct {
		kind           fantasy.PartKind
		text, producer string
		sig, encrypted string
	}
	var parts []got
	for _, p := range resp.Message.Parts {
		g := got{kind: p.Kind, text: p.Text}
		if r := p.Reasoning; r != nil {
			g.text, g.producer, g.sig, g.encrypted = r.Text, r.Producer, string(r.Signature), string(r.Encrypted)
		}
		parts = append(parts, g)
	}
	R, T, C := fantasy.PartReasoning, fantasy.PartText, fantasy.PartToolCall
	want := []got{
		{R, "ab", "x", "SIG", ""},
		{T, "hi", "", "", ""},
		{R, "c", "y", "", ""},
		{R, "d", "z", "", ""},
		{kind: C},
		{R, "", "y", "", "E"},
		{R, "plain", "chatcompletions:m", "", ""},
	}
	if !reflect.DeepEqual(parts, want) {
		t.Errorf("parts\n got %+v\nwant %+v", parts, want)
	}
	if id := resp.Message.Parts[0].Reasoning.ID; id != "r1" {
		t.Errorf("reasoning ID %q, want r1", id)
	}
	if resp.Usage.CostUSD != 0.0125 || resp.Usage.InputTokens != 3 {
		t.Errorf("usage %+v", resp.Usage)
	}
	for _, it := range items {
		if it.ev.Kind == fantasy.EventReasoningDelta && it.ev.Delta == "" {
			t.Error("empty reasoning delta emitted")
		}
	}
}

func TestMemberError(t *testing.T) {
	_, _, err := hooked(sseBody(`{"id":"c","choices":[{"delta":{"rd":"boom"}}]}`))
	if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.Message != "malformed stream chunk" || fe.Cause.Error() != "boom" {
		t.Fatalf("err %v", err)
	}
}

func TestMemberNames(t *testing.T) {
	var seen []string
	d := ChunkDecoder{Member: func(in any, name, value []byte) error {
		seen = append(seen, reflect.TypeOf(in).Elem().Name()+"."+string(name)+"="+string(value))
		return nil
	}}
	var c Chunk
	data := `{"id":"x","provider":"P","choices":[{"index":0,"native":"n","delta":{"r\u0064":[{"k\u0065y":1}],"tool_calls":[{"index":0,"extra":true,"function":{"name":"f"}}]}}],"usage":{"cost":1.5,"is_byok":false}}`
	if err := d.Decode([]byte(data), &c); err != nil {
		t.Fatal(err)
	}
	want := []string{`Chunk.provider="P"`, `Choice.native="n"`, `Delta.rd=[{"k\u0065y":1}]`, `ToolCall.extra=true`, `Usage.is_byok=false`}
	if !reflect.DeepEqual(seen, want) || c.Usage.Cost != 1.5 {
		t.Fatalf("seen %q cost %v", seen, c.Usage.Cost)
	}
}

func TestHooksShapeRequest(t *testing.T) {
	cache := &fantasy.CacheHint{}
	mark := jsontext.Value(`{"type":"ephemeral"}`)
	set := func(extra *map[string]jsontext.Value, k string, v jsontext.Value) {
		if *extra == nil {
			*extra = map[string]jsontext.Value{}
		}
		(*extra)[k] = v
	}
	prepare := func(_ context.Context, c *Call) error {
		set(&c.Request.Extra, "model_seen", jsontext.Value(`"`+c.Src.Model+`"`))
		return nil
	}
	hooks := func(req *fantasy.Request) Hooks {
		return Hooks{
			Part: func(p *fantasy.Part, m *Message, extra *map[string]jsontext.Value) bool {
				if p.Kind == fantasy.PartReasoning {
					if p.Reasoning.Producer != "mine" {
						return false
					}
					// Reasoning comes after the message's tool calls.
					set(&m.Extra, "rd", jsontext.Value(`"`+p.Reasoning.Text+`/`+m.ToolCalls[0].ID+`"`))
					return true
				}
				if p.Cache != nil {
					set(extra, "cache_control", mark)
				}
				return false
			},
		}
	}
	rt := &fixedRT{status: 200, body: sseBody(`{"id":"r","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)}
	var sent []byte
	c := &Client{
		Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: spyRT{rt, &sent}}},
		Adapter:   Adapter{Prepare: prepare, Hooks: hooks},
	}
	withCache := func(p fantasy.Part) fantasy.Part { p.Cache = cache; return p }
	req := &fantasy.Request{
		Model:  "m",
		System: []fantasy.Part{fantasy.TextPart("s1"), withCache(fantasy.TextPart("s2"))},
		Messages: []fantasy.Message{
			{Role: fantasy.RoleUser, Parts: []fantasy.Part{withCache(fantasy.TextPart("u"))}},
			{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.TextPart("look"), withCache(fantasy.FilePart("image/png", []byte{1}))}},
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
				{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "think", Producer: "mine"}},
				{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "other", Producer: "chatcompletions:m"}},
				fantasy.TextPart("a"),
				withCache(fantasy.ToolCallPart(fantasy.ToolCall{ID: "t1", Name: "f", Input: jsontext.Value(`{}`)})),
			}},
			{Role: fantasy.RoleTool, Parts: []fantasy.Part{
				fantasy.ToolResultPart(fantasy.ToolResult{CallID: "t1", Parts: []fantasy.Part{fantasy.TextPart("r1")}}),
				withCache(fantasy.ToolResultPart(fantasy.ToolResult{CallID: "t1", Parts: []fantasy.Part{fantasy.TextPart("r2")}})),
			}},
		},
	}
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	var body struct {
		ModelSeen string           `json:"model_seen"`
		Messages  []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(sent, &body); err != nil {
		t.Fatal(err)
	}
	has := func(v any) bool { m, _ := v.(map[string]any); return m["cache_control"] != nil }
	ms := body.Messages
	sys := ms[0]["content"].([]any)
	img := ms[2]["content"].([]any)
	asst := ms[3]
	switch {
	case body.ModelSeen != "m":
		t.Error("Prepare did not see the source request")
	case has(sys[0]) || !has(sys[1]) || has(ms[0]):
		t.Errorf("system cache: %v", ms[0])
	case !has(ms[1]):
		t.Errorf("simple user cache: %v", ms[1])
	case has(img[0]) || !has(img[1]):
		t.Errorf("multipart user cache: %v", ms[2])
	case asst["rd"] != "think/t1" || asst["reasoning_content"] != "other" || has(asst) || !has(asst["tool_calls"].([]any)[0]):
		t.Errorf("assistant: %v", asst)
	case has(ms[4]) || !has(ms[5]):
		t.Errorf("tool results: %v %v", ms[4], ms[5])
	}
}

type spyRT struct {
	rt   http.RoundTripper
	body *[]byte
}

func (s spyRT) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	*s.body = b
	r.Body = io.NopCloser(bytes.NewReader(b))
	return s.rt.RoundTrip(r)
}

// TestPreamble: only a chunk as empty as Azure's prompt_filter_results
// preamble is skipped; a metadata-only first chunk starts the stream.
func TestPreamble(t *testing.T) {
	for _, tt := range []struct {
		first, model string
	}{
		{`{"choices":[],"created":0,"id":"","model":"","object":"","prompt_filter_results":[{"prompt_index":0}]}`, "real"},
		{`{"id":"","object":"chat.completion.chunk","created":5,"model":"meta","choices":[]}`, "meta"},
		{`{"id":"","model":"meta","choices":[]}`, "meta"},
		{`{"id":"","object":"chat.completion.chunk","choices":[]}`, ""},
	} {
		items, resp, err := hooked(sseBody(tt.first, `{"id":"c","model":"real","choices":[{"delta":{"content":"x"},"finish_reason":"stop"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		checkContract(t, items)
		if resp.Info.Model != tt.model {
			t.Errorf("%s: Start model %q, want %q", tt.first, resp.Info.Model, tt.model)
		}
	}
}

// TestReasoningPartIDs: pieces of one producer stay one part until a piece
// names a different item.
func TestReasoningPartIDs(t *testing.T) {
	body := sseBody(
		`{"id":"c","model":"m","choices":[{"delta":{"rd":[{"text":"a","id":"rs_1","producer":"x"},{"text":"b","producer":"x"}]}}]}`,
		`{"id":"c","choices":[{"delta":{"rd":[{"text":"c","id":"rs_1","producer":"x"},{"text":"d","id":"rs_2","producer":"x"}]}}]}`,
		`{"id":"c","choices":[{"delta":{"rd":[{"encrypted":"RQ==","id":"rs_2","producer":"x"}]},"finish_reason":"stop"}]}`)
	items, resp, err := hooked(body)
	if err != nil {
		t.Fatal(err)
	}
	checkContract(t, items)
	var got []string
	for _, p := range resp.Message.Parts {
		got = append(got, p.Reasoning.Text+"/"+p.Reasoning.ID+"/"+string(p.Reasoning.Encrypted))
	}
	if want := []string{"abc/rs_1/", "d/rs_2/E"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("parts %q, want %q", got, want)
	}
}

// TestPartHookGetsCopy: the hook sees a copy of the part, so editing it
// corrupts neither the caller's history nor pretends to change the wire:
// the request changes through m and extra.
func TestPartHookGetsCopy(t *testing.T) {
	var sent []byte
	rt := &fixedRT{status: 200, body: sseBody(`{"id":"r","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)}
	var saw string
	c := &Client{
		Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: spyRT{rt, &sent}}},
		Adapter: Adapter{Hooks: func(*fantasy.Request) Hooks {
			return Hooks{Part: func(p *fantasy.Part, m *Message, extra *map[string]jsontext.Value) bool {
				if p.Kind != fantasy.PartText {
					return false
				}
				saw = p.Text
				p.Text = "edited by hook"
				if *extra == nil {
					*extra = map[string]jsontext.Value{}
				}
				(*extra)["via_extra"] = jsontext.Value(`true`)
				return false
			}}
		}},
	}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.TextPart("hello")}}}}
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	if saw != "hello" {
		t.Errorf("hook saw %q, want %q", saw, "hello")
	}
	if got := req.Messages[0].Parts[0].Text; got != "hello" {
		t.Errorf("hook edit reached the caller's history: %q", got)
	}
	if bytes.Contains(sent, []byte("edited by hook")) || !bytes.Contains(sent, []byte(`"content":"hello"`)) {
		t.Errorf("sent %s", sent)
	}
	if !bytes.Contains(sent, []byte(`"via_extra":true`)) {
		t.Errorf("extra edit did not reach the wire: %s", sent)
	}
}

// TestSystemPartHookGetsCopy: system parts get the same copy as message
// parts, although knownParts hands over req.System's own backing array
// when every part is known; before, a hook edit to p rewrote the caller's
// history.
func TestSystemPartHookGetsCopy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		system []fantasy.Part
		texts  []string // req.System[i].Text after the call, "" for a dropped part
	}{
		{"string content", []fantasy.Part{fantasy.TextPart("s1")}, []string{"s1"}},
		{"array content", []fantasy.Part{fantasy.TextPart("s1"), fantasy.TextPart("s2")}, []string{"s1", "s2"}},
		{"unknown dropped", []fantasy.Part{fantasy.TextPart("s1"), {}, fantasy.TextPart("s2")}, []string{"s1", "", "s2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []byte
			var saw []string
			rt := &fixedRT{status: 200, body: sseBody(`{"id":"r","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)}
			c := &Client{
				Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: spyRT{rt, &sent}}},
				Adapter: Adapter{Hooks: func(*fantasy.Request) Hooks {
					return Hooks{Part: func(p *fantasy.Part, m *Message, extra *map[string]jsontext.Value) bool {
						if m.Role != RoleSystem || p.Kind != fantasy.PartText {
							return false
						}
						saw = append(saw, p.Text)
						p.Text = "edited by hook"
						if *extra == nil {
							*extra = map[string]jsontext.Value{}
						}
						(*extra)["via_extra"] = jsontext.Value(`true`)
						return false
					}}
				}},
			}
			req := &fantasy.Request{Model: "m", System: tc.system, Messages: []fantasy.Message{fantasy.User("hi")}}
			if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
				t.Fatal(err)
			}
			for i, want := range tc.texts {
				if got := req.System[i].Text; got != want {
					t.Errorf("System[%d].Text = %q, want %q: the hook edit reached the caller's history", i, got, want)
				}
			}
			var want []string
			for _, s := range tc.texts {
				if s != "" {
					want = append(want, s)
				}
			}
			if !reflect.DeepEqual(saw, want) {
				t.Errorf("hook saw %q, want %q", saw, want)
			}
			if bytes.Contains(sent, []byte("edited by hook")) {
				t.Errorf("hook edit reached the wire: %s", sent)
			}
			for _, s := range want {
				if !bytes.Contains(sent, []byte(`"`+s+`"`)) {
					t.Errorf("system text %q missing from the wire: %s", s, sent)
				}
			}
			if !bytes.Contains(sent, []byte(`"via_extra":true`)) {
				t.Errorf("extra edit did not reach the wire: %s", sent)
			}
		})
	}
}
