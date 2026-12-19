package v1compat

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"strings"
	"testing"

	v1 "charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openai"
	v2 "charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/internal/cassette"
)

// norm is a StreamPart reduced to what a consumer can observe, with the
// deltas of one block merged (v1's providers and the bridge may chunk the
// same text differently) and keepalives dropped (v1's Anthropic provider
// reports every event it does not know as one; v2 only the pings).
type norm struct {
	Type                  v1.StreamPartType
	ID, Name, Input, Text string
	Executed              bool
	Finish                v1.FinishReason
	Usage                 v1.Usage
}

func normalize(parts []v1.StreamPart) (out []norm) {
	for _, p := range parts {
		n := norm{p.Type, p.ID, p.ToolCallName, p.ToolCallInput, p.Delta, p.ProviderExecuted, p.FinishReason, p.Usage}
		switch p.Type {
		case v1.StreamPartTypeKeepalive, v1.StreamPartTypeWarnings:
			continue
		case v1.StreamPartTypeToolInputDelta: // v1's Anthropic provider puts the delta in ToolCallInput
			n.Text, n.Input = p.Delta+p.ToolCallInput, ""
		case v1.StreamPartTypeReasoningDelta:
			if p.Delta == "" {
				continue // signature carrier
			}
		}
		if last := len(out) - 1; last >= 0 && out[last].Type == n.Type && out[last].ID == n.ID && strings.HasSuffix(string(n.Type), "delta") {
			out[last].Text += n.Text
			continue
		}
		out = append(out, n)
	}
	return out
}

func drain(t *testing.T, lm v1.LanguageModel, call v1.Call) []v1.StreamPart {
	t.Helper()
	s, err := lm.Stream(t.Context(), call)
	if err != nil {
		t.Fatal(err)
	}
	var parts []v1.StreamPart
	for p := range s {
		parts = append(parts, p)
	}
	return parts
}

// TestStreamOrderMatchesV1 replays one recording through v1's own provider
// and through the bridge over the v2 client, and requires the same
// StreamParts: same order, ids, tool calls, finish reason and usage.
func TestStreamOrderMatchesV1(t *testing.T) {
	call := v1.Call{Prompt: v1.Prompt{v1.NewSystemMessage("s"), v1.NewUserMessage("hi")}, MaxOutputTokens: new(int64(4000))}
	native := func(tg target, rp http.RoundTripper, model string) v1.LanguageModel {
		hc := &http.Client{Transport: rp}
		var p v1.Provider
		var err error
		if tg.api == "messages" {
			p, err = anthropic.New(anthropic.WithAPIKey("k"), anthropic.WithHTTPClient(hc))
		} else {
			p, err = openai.New(openai.WithAPIKey("k"), openai.WithHTTPClient(hc))
		}
		if err != nil {
			t.Fatal(err)
		}
		lm, err := p.LanguageModel(t.Context(), model)
		if err != nil {
			t.Fatal(err)
		}
		return lm
	}
	cases := []struct {
		target
		name string
	}{
		{target{"TestAnthropicCommon", "claude-sonnet-4", "messages", "anthropic"}, "simple_streaming"},
		{target{"TestAnthropicCommon", "claude-sonnet-4", "messages", "anthropic"}, "tool_streaming"},
		{target{"TestAnthropicCommon", "claude-sonnet-4", "messages", "anthropic"}, "multi_tool_streaming"},
		{target{"TestAnthropicThinking", "claude-sonnet-4", "messages", "anthropic"}, "thinking-streaming"},
		{target{"TestOpenAICommon", "openai-gpt-4o", "chatcompletions", "openai"}, "simple_streaming"},
		{target{"TestOpenAICommon", "openai-gpt-4o", "chatcompletions", "openai"}, "tool_streaming"},
		{target{"TestOpenAICommon", "openai-gpt-4o", "chatcompletions", "openai"}, "multi_tool_streaming"},
		{target{"TestOpenAICommon", "openai-gpt-5", "chatcompletions", "openai"}, "tool_streaming"},
	}
	for _, c := range cases {
		t.Run(c.suite+"/"+c.model+"/"+c.name, func(t *testing.T) {
			bridged, _, is := c.open(t, c.name)
			ref := native(c.target, cassette.NewReplayer(is), modelID(is))
			for turn := range is {
				want, got := normalize(drain(t, ref, call)), normalize(drain(t, bridged, call))
				for i := range got {
					if got[i].Type == v1.StreamPartTypeFinish && c.api != "messages" {
						got[i].ID = "" // v1's OpenAI provider leaves the finish id empty; the bridge reports the response id
					}
				}
				if len(want) != len(got) {
					t.Fatalf("turn %d: %d parts, v1 has %d\n got %+v\nwant %+v", turn, len(got), len(want), got, want)
				}
				for i := range want {
					if got[i] != want[i] {
						t.Errorf("turn %d part %d:\n got %+v\nwant %+v", turn, i, got[i], want[i])
					}
				}
			}
		})
	}
}

func fake(turns ...fantasytest.Turn) v1.LanguageModel {
	return LanguageModel(&fantasytest.Fake{Turns: turns, API: "messages"}, WithModel("m"), WithProvider("anthropic"))
}

// TestErrors: v2 errors keep their kind through errors.Is and arrive in the
// v1 shape (*ProviderError) Crush's retry and failure code matches on.
func TestErrors(t *testing.T) {
	hdr := http.Header{"Retry-After": {"7"}, "X-Request-Id": {"req_1"}}
	for _, tc := range []struct {
		name  string
		err   *v2.Error
		kind  v2.ErrorKind
		check func(*v1.ProviderError) bool
	}{
		{"rate limit", &v2.Error{Kind: v2.ErrRateLimit, Status: 429, Message: "slow down", Header: hdr, RequestID: "req_1"},
			v2.ErrRateLimit, func(p *v1.ProviderError) bool {
				return p.IsRetryable() && p.StatusCode == 429 && p.ResponseHeaders["retry-after"] == "7" && p.Title == "too many requests" && p.RequestID == "req_1"
			}},
		{"overflow", &v2.Error{Kind: v2.ErrContextOverflow, Status: 400, Message: "prompt is too long"},
			v2.ErrContextOverflow, func(p *v1.ProviderError) bool { return p.IsContextTooLarge() && !p.IsRetryable() }},
		{"midstream overloaded", &v2.Error{Kind: v2.ErrOverloaded, Code: "overloaded_error", Message: "Overloaded"},
			v2.ErrOverloaded, func(p *v1.ProviderError) bool { return p.IsRetryable() && p.ErrorType == "overloaded_error" }},
		{"local auth", &v2.Error{Kind: v2.ErrAuth, Message: "signing failed"},
			v2.ErrAuth, func(p *v1.ProviderError) bool { return p.AuthError }},
		{"401", &v2.Error{Kind: v2.ErrAuth, Status: 401, Message: "bad key"},
			v2.ErrAuth, func(p *v1.ProviderError) bool { return !p.AuthError && p.StatusCode == 401 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := v1.Call{Prompt: v1.Prompt{v1.NewUserMessage("hi")}}
			_, err := fake(fantasytest.Turn{Err: tc.err}).Generate(t.Context(), call)
			pe, ok := errors.AsType[*v1.ProviderError](err)
			if !ok || !errors.Is(err, tc.kind) || !tc.check(pe) {
				t.Fatalf("Generate: %#v", err)
			}
			if fe, ok := errors.AsType[*v2.Error](err); !ok || fe.Kind != tc.kind {
				t.Errorf("the v2 error is lost: %v", err)
			}
			parts := drain(t, fake(fantasytest.Turn{Parts: []v2.Part{v2.TextPart("a")}, Err: tc.err}), call)
			last := parts[len(parts)-1]
			if last.Type != v1.StreamPartTypeError || !errors.Is(last.Error, tc.kind) {
				t.Errorf("stream ends %+v", last)
			}
			for _, p := range parts[:len(parts)-1] {
				if p.Type == v1.StreamPartTypeFinish {
					t.Error("finish before the error")
				}
			}
		})
	}
	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := fake(fantasytest.Turn{Parts: []v2.Part{v2.TextPart("a")}}).Generate(ctx, v1.Call{})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("cut stream", func(t *testing.T) {
		m := LanguageModel(v2.ModelFunc(func(context.Context, *v2.Request) iter.Seq2[v2.Event, error] {
			return func(yield func(v2.Event, error) bool) {
				yield(v2.Event{Kind: v2.EventStart, Info: &v2.ResponseInfo{}}, nil)
			}
		}))
		parts := drain(t, m, v1.Call{})
		pe, ok := errors.AsType[*v1.ProviderError](parts[len(parts)-1].Error)
		if !ok || !pe.IsRetryable() {
			t.Errorf("got %+v", parts)
		}
		if _, err := m.Generate(t.Context(), v1.Call{}); !errors.Is(err, errors.Unwrap(v1.NewIncompleteStreamError())) {
			t.Errorf("Generate: %v", err)
		}
	})
}

// TestStreamShapes covers what the recordings do not: an invalid (cut off)
// call, usage with cache tokens, early stop by the consumer, and the
// request the bridge builds from v1's settings.
func TestStreamShapes(t *testing.T) {
	cut := v2.ToolCall{ID: "c1", Name: "weather", Input: []byte(`"{\"loc"`), Invalid: true}
	turn := fantasytest.Turn{Parts: []v2.Part{v2.ToolCallPart(cut)}, Finish: v2.FinishLength,
		Usage: v2.Usage{InputTokens: 100, CacheReadTokens: 60, CacheWriteTokens: 10, OutputTokens: 5}}
	m := fake(turn)
	parts := normalize(drain(t, m, v1.Call{}))
	want := []norm{
		{Type: v1.StreamPartTypeToolInputStart, ID: "c1", Name: "weather"},
		{Type: v1.StreamPartTypeToolInputDelta, ID: "c1", Text: `{"loc`},
		{Type: v1.StreamPartTypeToolInputEnd, ID: "c1"},
		{Type: v1.StreamPartTypeToolCall, ID: "c1", Name: "weather", Input: `{"loc`},
		{Type: v1.StreamPartTypeFinish, ID: "fake-1", Finish: v1.FinishReasonLength, Usage: v1.Usage{InputTokens: 30, OutputTokens: 5, TotalTokens: 105, CacheReadTokens: 60, CacheCreationTokens: 10}},
	}
	if len(parts) != len(want) {
		t.Fatalf("%+v", parts)
	}
	for i := range want {
		if parts[i] != want[i] {
			t.Errorf("part %d: got %+v want %+v", i, parts[i], want[i])
		}
	}
	resp, err := fake(turn).Generate(t.Context(), v1.Call{})
	if err != nil {
		t.Fatal(err)
	}
	if tc := resp.Content.ToolCalls(); len(tc) != 1 || !tc[0].Invalid || tc[0].Input != `{"loc` || resp.FinishReason != v1.FinishReasonLength {
		t.Errorf("%+v", resp)
	}

	s, _ := fake(fantasytest.Turn{Parts: []v2.Part{v2.TextPart("a b")}}).Stream(t.Context(), v1.Call{})
	n := 0
	for range s { // the bridge must stop reading when the consumer does
		n++
		break
	}
	if n != 1 {
		t.Error(n)
	}
}

func TestRequest(t *testing.T) {
	var got *v2.Request
	lm := LanguageModel(v2.ModelFunc(func(_ context.Context, r *v2.Request) iter.Seq2[v2.Event, error] {
		got = r
		return func(yield func(v2.Event, error) bool) {}
	}), WithModel("m"), WithHeader("X-A", "1"), WithHeader("X-B", "2"))
	temp, topK := 0.5, int64(7)
	lm.Generate(t.Context(), v1.Call{
		Prompt: v1.Prompt{
			v1.NewSystemMessage("sys"),
			v1.NewUserMessage("hi"),
			{Role: v1.MessageRoleAssistant, Content: []v1.MessagePart{v1.ToolCallPart{ToolCallID: "c1", ToolName: "w", Input: `{}`}}},
			{Role: v1.MessageRoleTool, Content: []v1.MessagePart{v1.ToolResultPart{ToolCallID: "c1", Output: v1.ToolResultOutputContentText{Text: "40 C"}}}},
		},
		Tools:       []v1.Tool{v1.FunctionTool{Name: "w", InputSchema: map[string]any{"type": "object"}}, v1.ProviderDefinedTool{Name: "web"}},
		ToolChoice:  new(v1.SpecificToolChoice("w")),
		Temperature: &temp, TopK: &topK, PresencePenalty: &temp,
		Headers: map[string]string{"X-B": "3"}, UserAgent: "ua",
	})
	if got == nil || got.Model != "m" || len(got.System) != 1 || len(got.Messages) != 3 || got.Messages[2].Role != v2.RoleTool ||
		got.Messages[2].Parts[0].ToolResult.Name != "w" || got.Messages[2].Parts[0].ToolResult.Parts[0].Text != "40 C" ||
		len(got.Tools) != 1 || string(got.Tools[0].Schema) != `{"type":"object"}` || got.ToolChoice != (v2.ToolChoice{Mode: v2.ToolNamed, Name: "w"}) ||
		*got.TopK != 7 || got.Header.Get("X-A") != "1" || got.Header.Get("X-B") != "3" || got.Header.Get("User-Agent") != "ua" {
		t.Fatalf("%+v", got)
	}
}
