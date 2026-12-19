package v1compat

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/http"
	"slices"
	"strings"
	"testing"

	v1 "charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	v2 "charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/fantasytest"
)

func seq(items ...any) v2.Model {
	return v2.ModelFunc(func(context.Context, *v2.Request) iter.Seq2[v2.Event, error] {
		return func(yield func(v2.Event, error) bool) {
			for _, it := range items {
				var err error
				ev, _ := it.(v2.Event)
				if e, ok := it.(error); ok {
					err = e
				}
				if !yield(ev, err) {
					return
				}
			}
		}
	})
}

func TestConstructorRejectsNil(t *testing.T) {
	defer func() {
		r := recover()
		if s, _ := r.(string); !strings.Contains(s, "v1compat") || !strings.Contains(s, "nil") {
			t.Errorf("recovered %v, want a v1compat message about a nil model", r)
		}
	}()
	LanguageModel(nil)
}

var start = v2.Event{Kind: v2.EventStart, Info: &v2.ResponseInfo{}}

func partEv(k v2.EventKind, i int, p *v2.Part) v2.Event { return v2.Event{Kind: k, Index: i, Part: p} }

// TestMalformedStreams: a model that breaks the stream contract gets a v1
// Error part, never a panic in the consumer's range loop.
func TestMalformedStreams(t *testing.T) {
	text, call := &v2.Part{Kind: v2.PartText}, &v2.Part{Kind: v2.PartToolCall, ToolCall: &v2.ToolCall{ID: "c", Name: "n"}}
	for name, evs := range map[string][]any{
		"delta before any part":     {start, v2.Event{Kind: v2.EventTextDelta, Index: 0, Delta: "x"}},
		"reasoning delta unopened":  {start, v2.Event{Kind: v2.EventReasoningDelta, Index: 3}},
		"tool delta negative index": {start, v2.Event{Kind: v2.EventToolInputDelta, Index: -1}},
		"part end unopened":         {start, partEv(v2.EventPartEnd, 2, text)},
		"part end without a part":   {start, partEv(v2.EventPartStart, 0, text), partEv(v2.EventPartEnd, 0, nil)},
		"part start without a part": {start, partEv(v2.EventPartStart, 0, nil)},
		"part start skips an index": {start, partEv(v2.EventPartStart, 4, text), v2.Event{Kind: v2.EventTextDelta, Index: 4}},
		"usage without usage":       {start, v2.Event{Kind: v2.EventUsage}},
		"tool call without call":    {start, partEv(v2.EventPartStart, 0, &v2.Part{Kind: v2.PartToolCall})},
		"reasoning without data":    {start, partEv(v2.EventPartStart, 0, &v2.Part{Kind: v2.PartReasoning}), partEv(v2.EventPartEnd, 0, &v2.Part{Kind: v2.PartReasoning})},
		"provider without data":     {start, partEv(v2.EventPartStart, 0, &v2.Part{Kind: v2.PartProvider}), partEv(v2.EventPartEnd, 0, &v2.Part{Kind: v2.PartProvider})},
		"ended tool call is nil":    {start, partEv(v2.EventPartStart, 0, call), partEv(v2.EventPartEnd, 0, &v2.Part{Kind: v2.PartToolCall})},
		"response restarts":         {start, partEv(v2.EventPartStart, 0, text), start, v2.Event{Kind: v2.EventFinish}},
	} {
		t.Run(name, func(t *testing.T) {
			parts := drain(t, LanguageModel(seq(evs...)), v1.Call{})
			if last := parts[len(parts)-1]; last.Type != v1.StreamPartTypeError || last.Error == nil {
				t.Errorf("ends with %+v", last)
			}
			for _, p := range parts {
				if p.Type == v1.StreamPartTypeFinish {
					t.Error("finish after a contract break")
				}
			}
		})
	}
}

// TestMalformedGenerate: parts whose kind names a nil field are an error.
func TestMalformedGenerate(t *testing.T) {
	for _, k := range []v2.PartKind{v2.PartReasoning, v2.PartFile, v2.PartToolCall, v2.PartProvider} {
		t.Run(k.String(), func(t *testing.T) {
			m := seq(start, partEv(v2.EventPartStart, 0, &v2.Part{Kind: k}), partEv(v2.EventPartEnd, 0, &v2.Part{Kind: k}), v2.Event{Kind: v2.EventFinish})
			if _, err := LanguageModel(m).Generate(t.Context(), v1.Call{}); err == nil {
				t.Error("no error")
			}
		})
	}
}

const gemFn = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"weather\",\"args\":{\"location\":\"Rome\"}}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":1,\"totalTokenCount\":11}}\n\n"
const gemText = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"40 C in Rome\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":1,\"totalTokenCount\":11}}\n\n"

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestGeminiCallIDsAreUnique: v2's Gemini client names calls call_1, call_2
// per response, so each step of v1's agent would reuse call_1. The bridge
// gives a call whose id the conversation already has a fresh one, and the
// results the agent files under it pair with it in the v2 request.
func TestGeminiCallIDsAreUnique(t *testing.T) {
	bodies := []string{gemFn, gemFn, gemText}
	n := 0
	gc := generatecontent.New("k")
	gc.Transport.HTTP = &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		io.Copy(io.Discard, r.Body)
		b := bodies[n]
		n++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(b)), Request: r}, nil
	})}
	var sent []*v2.Request
	lm := LanguageModel(gc, WithModel("gemini-2.5-flash"), WithPrepare(func(r *v2.Request, _ v1.Call) { sent = append(sent, r.Clone()) }))
	weather := v1.NewAgentTool("weather", "w", func(ctx context.Context, in weatherInput, _ v1.ToolCall) (v1.ToolResponse, error) {
		return v1.NewTextResponse("40 C"), nil
	})
	res, err := v1.NewAgent(lm, v1.WithTools(weather)).Generate(t.Context(), v1.AgentCall{Prompt: "weather?"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, st := range res.Steps {
		for _, c := range st.Content {
			if tc, ok := c.(v1.ToolCallContent); ok {
				ids = append(ids, tc.ToolCallID)
			}
		}
	}
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("call ids %v", ids)
	}
	if ids[0] != "call_1" {
		t.Errorf("an id the conversation does not have yet was rewritten: %s", ids[0])
	}
	last := sent[len(sent)-1]
	var calls, results []string
	for _, m := range last.Messages {
		for _, p := range m.Parts {
			switch p.Kind {
			case v2.PartToolCall:
				calls = append(calls, p.ToolCall.ID)
			case v2.PartToolResult:
				results = append(results, p.ToolResult.CallID)
			}
		}
	}
	if len(calls) != 2 || len(results) != 2 || calls[0] != results[0] || calls[1] != results[1] || calls[0] == calls[1] {
		t.Errorf("calls %v results %v", calls, results)
	}
}

// TestSignatureToolID: a Gemini signature that precedes a call is stored
// with that call's id, as v1's Google provider does.
func TestSignatureToolID(t *testing.T) {
	sig := &v2.Reasoning{Signature: []byte("SIG"), Producer: "generatecontent:m"}
	turn := fantasytest.Turn{Parts: []v2.Part{{Kind: v2.PartReasoning, Reasoning: sig}, v2.ToolCallPart(v2.ToolCall{ID: "call_1", Name: "w", Input: []byte(`{}`)})}}
	lm := func() v1.LanguageModel {
		return LanguageModel(&fantasytest.Fake{Turns: []fantasytest.Turn{turn}, API: "generatecontent"}, WithModel("m"))
	}
	toolID := func(m v1.ProviderMetadata) string {
		g, ok := m[google.Name].(*google.ReasoningMetadata)
		if !ok {
			return "<none>"
		}
		return g.ToolID
	}
	for _, p := range drain(t, lm(), v1.Call{}) {
		if p.Type == v1.StreamPartTypeReasoningEnd {
			if got := toolID(p.ProviderMetadata); got != "call_1" {
				t.Errorf("stream: ToolID %q", got)
			}
		}
	}
	resp, err := lm().Generate(t.Context(), v1.Call{})
	if err != nil {
		t.Fatal(err)
	}
	if got := toolID(resp.Content.Reasoning()[0].ProviderMetadata); got != "call_1" {
		t.Errorf("generate: ToolID %q", got)
	}
}

// TestCacheHintRules: only a cache-control option under the "anthropic" key
// with a type is a hint, as in v1.
func TestCacheHintRules(t *testing.T) {
	cc := func(typ string) *anthropic.ProviderCacheControlOptions {
		return &anthropic.ProviderCacheControlOptions{CacheControl: anthropic.CacheControl{Type: typ}}
	}
	for _, tc := range []struct {
		name string
		opts v1.ProviderOptions
		want bool
	}{
		{"ephemeral", v1.ProviderOptions{anthropic.Name: cc("ephemeral")}, true},
		{"empty type", v1.ProviderOptions{anthropic.Name: cc("")}, false},
		{"other key", v1.ProviderOptions{"openrouter": cc("ephemeral")}, false},
		{"nothing", nil, false},
	} {
		if got := cacheIn(tc.opts) != nil; got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// TestErrorShapes: the fields v1's providers fill that Crush reads.
func TestErrorShapes(t *testing.T) {
	call := v1.Call{Prompt: v1.Prompt{v1.NewUserMessage("hi")}}
	pe := func(t *testing.T, err error) *v1.ProviderError {
		p, ok := errors.AsType[*v1.ProviderError](err)
		if !ok {
			t.Fatalf("%#v", err)
		}
		return p
	}
	t.Run("529 title", func(t *testing.T) {
		_, err := fake(fantasytest.Turn{Err: &v2.Error{Kind: v2.ErrOverloaded, API: "messages", Status: 529, Code: "overloaded_error", Message: "Overloaded"}}).Generate(t.Context(), call)
		if p := pe(t, err); p.Title != "provider overloaded" || p.ErrorType != "overloaded_error" {
			t.Errorf("%+v", p)
		}
	})
	t.Run("mid-stream", func(t *testing.T) {
		turn := fantasytest.Turn{Parts: []v2.Part{v2.TextPart("a")}, Err: &v2.Error{Kind: v2.ErrOverloaded, API: "messages", Code: "overloaded_error", Message: "Overloaded"}}
		parts := drain(t, fake(turn), call)
		p := pe(t, parts[len(parts)-1].Error)
		if p.StatusCode != 200 || p.Title != "provider overloaded" || !p.IsRetryable() {
			t.Errorf("%+v", p)
		}
		if _, err := fake(turn).Generate(t.Context(), call); pe(t, err).StatusCode != 200 {
			t.Errorf("generate: %v", err)
		}
	})
	t.Run("openai type", func(t *testing.T) {
		body := `{"error":{"message":"m","type":"invalid_request_error","code":"context_length_exceeded"}}`
		_, err := fake(fantasytest.Turn{Err: &v2.Error{Kind: v2.ErrContextOverflow, API: "chatcompletions", Status: 400, Code: "context_length_exceeded", Message: "m", Body: []byte(body)}}).Generate(t.Context(), call)
		if p := pe(t, err); p.ErrorType != "invalid_request_error" {
			t.Errorf("ErrorType %q", p.ErrorType)
		}
	})
	for name, tc := range map[string]struct {
		msg        string
		used, size int
	}{
		"anthropic": {"prompt is too long: 210000 tokens > 200000 maximum", 210000, 200000},
		"openai":    {"This model's maximum context length is 128000 tokens. However, your messages resulted in 130000 tokens.", 130000, 128000},
		"vercel":    {"Input too long: 300 input tokens, limit is 200", 300, 200},
	} {
		t.Run("context "+name, func(t *testing.T) {
			_, err := fake(fantasytest.Turn{Err: &v2.Error{Kind: v2.ErrContextOverflow, Status: 400, Message: tc.msg}}).Generate(t.Context(), call)
			if p := pe(t, err); p.ContextUsedTokens != tc.used || p.ContextMaxTokens != tc.size || !p.IsContextTooLarge() {
				t.Errorf("%+v", p)
			}
		})
	}
}

// TestObjects: structured output goes through v1's tool path with the named
// tool forced, on both Generate and Stream.
func TestObjects(t *testing.T) {
	turn := fantasytest.Turn{Parts: []v2.Part{v2.ToolCallPart(v2.ToolCall{ID: "c", Name: "Person", Input: []byte(`{"name":"Ada","age":36}`)})}}
	sch := v1.Schema{Type: "object", Required: []string{"name", "age"}, Properties: map[string]*v1.Schema{"name": {Type: "string"}, "age": {Type: "integer"}}}
	call := v1.ObjectCall{Prompt: v1.Prompt{v1.NewUserMessage("who")}, Schema: sch, SchemaName: "Person"}
	check := func(t *testing.T, f *fantasytest.Fake) {
		r := f.Requests()[0]
		if r.ToolChoice != (v2.ToolChoice{Mode: v2.ToolNamed, Name: "Person"}) || len(r.Tools) != 1 || r.Tools[0].Name != "Person" || !strings.Contains(string(r.Tools[0].Schema), `"age"`) {
			t.Errorf("request %+v", r)
		}
	}
	t.Run("generate", func(t *testing.T) {
		f := &fantasytest.Fake{Turns: []fantasytest.Turn{turn}}
		resp, err := LanguageModel(f, WithModel("m")).GenerateObject(t.Context(), call)
		if err != nil {
			t.Fatal(err)
		}
		if o, _ := resp.Object.(map[string]any); o["name"] != "Ada" || o["age"] != float64(36) {
			t.Errorf("%+v", resp)
		}
		check(t, f)
	})
	t.Run("stream", func(t *testing.T) {
		f := &fantasytest.Fake{Turns: []fantasytest.Turn{turn}}
		s, err := LanguageModel(f, WithModel("m")).StreamObject(t.Context(), call)
		if err != nil {
			t.Fatal(err)
		}
		var last v1.ObjectStreamPart
		for p := range s {
			if p.Type == v1.ObjectStreamPartTypeError {
				t.Fatal(p.Error)
			}
			last = p
		}
		if last.Type != v1.ObjectStreamPartTypeFinish {
			t.Errorf("last %+v", last)
		}
		check(t, f)
	})
}

// TestPrepareModel: reasoning rebuilt from v1 metadata is produced for the
// model the request finally names, also when WithPrepare sets it.
func TestPrepareModel(t *testing.T) {
	f := &fantasytest.Fake{Turns: []fantasytest.Turn{{}}, API: "messages"}
	lm := LanguageModel(f, WithPrepare(func(r *v2.Request, _ v1.Call) { r.Model = "claude-x" }))
	_, err := lm.Generate(t.Context(), v1.Call{Prompt: v1.Prompt{{Role: v1.MessageRoleAssistant, Content: []v1.MessagePart{
		v1.ReasoningPart{Text: "t", ProviderOptions: v1.ProviderOptions{anthropic.Name: &anthropic.ReasoningOptionMetadata{Signature: "S"}}},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Requests()[0].Messages[0].Parts[0].Reasoning.Producer; got != "messages:claude-x" {
		t.Errorf("producer %s", got)
	}
}

// TestSignatureWaitsForItsPart: a Gemini signature's End is held until the
// next part says whether a call follows; whatever follows, nothing is lost
// and the order stays start, end, next part.
func TestSignatureWaitsForItsPart(t *testing.T) {
	sig := v2.Part{Kind: v2.PartReasoning, Reasoning: &v2.Reasoning{Signature: []byte("S"), Producer: "generatecontent:m"}}
	call := v2.ToolCallPart(v2.ToolCall{ID: "call_1", Name: "w", Input: []byte(`{}`)})
	for name, tc := range map[string]struct {
		parts []v2.Part
		want  []v1.StreamPartType
	}{
		"call": {[]v2.Part{sig, call}, []v1.StreamPartType{v1.StreamPartTypeReasoningStart, v1.StreamPartTypeReasoningEnd, v1.StreamPartTypeToolInputStart, v1.StreamPartTypeToolInputDelta, v1.StreamPartTypeToolInputEnd, v1.StreamPartTypeToolCall, v1.StreamPartTypeFinish}},
		"text": {[]v2.Part{sig, v2.TextPart("a")}, []v1.StreamPartType{v1.StreamPartTypeReasoningStart, v1.StreamPartTypeReasoningEnd, v1.StreamPartTypeTextStart, v1.StreamPartTypeTextDelta, v1.StreamPartTypeTextEnd, v1.StreamPartTypeFinish}},
		"last": {[]v2.Part{sig}, []v1.StreamPartType{v1.StreamPartTypeReasoningStart, v1.StreamPartTypeReasoningEnd, v1.StreamPartTypeFinish}},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fantasytest.Fake{Turns: []fantasytest.Turn{{Parts: tc.parts}}, API: "generatecontent"}
			var got []v1.StreamPartType
			for _, p := range drain(t, LanguageModel(f, WithModel("m")), v1.Call{}) {
				got = append(got, p.Type)
				if p.Type == v1.StreamPartTypeReasoningEnd {
					g, _ := p.ProviderMetadata[google.Name].(*google.ReasoningMetadata)
					if want := map[string]string{"call": "call_1"}[name]; g == nil || g.ToolID != want || g.Signature == "" {
						t.Errorf("metadata %+v", g)
					}
				}
			}
			if got = slices.Compact(got); !slices.Equal(got, tc.want) {
				t.Errorf("got %v\nwant %v", got, tc.want)
			}
		})
	}
}

// TestMetadata: the hook sees the response's id, headers and cost before v1
// sees the end of it, on both paths, and not for a failed stream.
func TestMetadata(t *testing.T) {
	info := &v2.ResponseInfo{ID: "r1", Model: "served", Header: http.Header{"X-Prism-Model-Id": {"m"}}}
	turn := fantasytest.Turn{Parts: []v2.Part{v2.TextPart("a")}, Usage: v2.Usage{InputTokens: 3, OutputTokens: 1, CostUSD: 0.25}}
	mk := func(turn fantasytest.Turn, got *[]v2.ResponseInfo, cost *[]float64) v1.LanguageModel {
		inner := &fantasytest.Fake{Turns: []fantasytest.Turn{turn}}
		m := v2.ModelFunc(func(ctx context.Context, r *v2.Request) iter.Seq2[v2.Event, error] {
			return func(yield func(v2.Event, error) bool) {
				for ev, err := range inner.Stream(ctx, r) {
					if ev.Kind == v2.EventStart {
						ev.Info = info
					}
					if !yield(ev, err) {
						return
					}
				}
			}
		})
		return LanguageModel(m, WithMetadata(func(i v2.ResponseInfo, u v2.Usage) { *got = append(*got, i); *cost = append(*cost, u.CostUSD) }))
	}
	var got []v2.ResponseInfo
	var cost []float64
	// called before Finish reached the consumer
	seen := -1
	lm := mk(turn, &got, &cost)
	for p := range func() v1.StreamResponse { s, _ := lm.Stream(t.Context(), v1.Call{}); return s }() {
		if p.Type == v1.StreamPartTypeFinish {
			seen = len(got)
		}
	}
	if seen != 1 || got[0].ID != "r1" || got[0].Header.Get("X-Prism-Model-Id") != "m" || cost[0] != 0.25 {
		t.Errorf("stream: seen %d, got %+v %v", seen, got, cost)
	}
	got, cost = nil, nil
	if _, err := mk(turn, &got, &cost).Generate(t.Context(), v1.Call{}); err != nil || len(got) != 1 || got[0].ID != "r1" || cost[0] != 0.25 {
		t.Errorf("generate: %v %+v %v", err, got, cost)
	}
	got, cost = nil, nil
	failed := fantasytest.Turn{Parts: []v2.Part{v2.TextPart("a")}, Err: &v2.Error{Kind: v2.ErrTransient}}
	drain(t, mk(failed, &got, &cost), v1.Call{})
	mk(failed, &got, &cost).Generate(t.Context(), v1.Call{})
	if len(got) != 0 {
		t.Errorf("called for failed responses: %+v", got)
	}
}

// TestMetadataFinishMessage: FinishRaw and FinishMessage on the finish event
// reach the metadata hook on both paths.
func TestMetadataFinishMessage(t *testing.T) {
	m := v2.ModelFunc(func(ctx context.Context, r *v2.Request) iter.Seq2[v2.Event, error] {
		return func(yield func(v2.Event, error) bool) {
			_ = yield(v2.Event{Kind: v2.EventStart, Info: &v2.ResponseInfo{ID: "r"}}, nil) &&
				yield(v2.Event{Kind: v2.EventFinish, Finish: v2.FinishUnknown, Info: &v2.ResponseInfo{FinishRaw: "MALFORMED_FUNCTION_CALL", FinishMessage: "bad call"}}, nil)
		}
	})
	var got []v2.ResponseInfo
	lm := LanguageModel(m, WithMetadata(func(i v2.ResponseInfo, _ v2.Usage) { got = append(got, i) }))
	drain(t, lm, v1.Call{})
	_, _ = lm.Generate(t.Context(), v1.Call{})
	if len(got) != 2 {
		t.Fatalf("hook calls: %+v", got)
	}
	for i, in := range got {
		if in.FinishRaw != "MALFORMED_FUNCTION_CALL" || in.FinishMessage != "bad call" {
			t.Errorf("call %d: %+v", i, in)
		}
	}
}
