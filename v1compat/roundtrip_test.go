package v1compat

import (
	"charm.land/fantasy/v2/internal/cassette"
	"context"
	"maps"
	"reflect"
	"strings"
	"testing"

	v1 "charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	v2 "charm.land/fantasy/v2"
)

var reasoning = []struct {
	target
	name string
}{
	{target{"TestAnthropicThinking", "claude-sonnet-4", "messages", "anthropic"}, "thinking"},
	{target{"TestAnthropicThinking", "claude-sonnet-4", "messages", "anthropic"}, "thinking-streaming"},
	{target{"TestAnthropicThinkingWithCacheControl", "claude-sonnet-4", "messages", "anthropic"}, "thinking"},
	{target{"TestGoogleThinking", "gemini-2.5-flash", "generatecontent", "google"}, "thinking"},
	{target{"TestGoogleThinking", "gemini-3-pro-preview", "generatecontent", "google"}, "thinking-streaming"},
	{target{"TestOpenAIResponsesWithSummaryThinking", "openai-gpt-5", "responses", "openai"}, "thinking"},
	{target{"TestOpenAIResponsesWithSummaryThinking", "openai-gpt-5", "responses", "openai"}, "thinking-streaming"},
	{target{"TestOpenAICompatibleThinking", "zai-glm-4-7-flash", "chatcompletions", "zai"}, "thinking"},
	{target{"TestAnthropicWebSearch", "", "messages", "anthropic"}, "generate"},
}

// responses replays every turn of a cassette through the v2 client under the bridge.
func replayed(t *testing.T, tg target, name string) (resps []*v2.Response, model string) {
	t.Helper()
	m, _, is := tg.open(t, name)
	l := m.(*lm)
	for range is {
		r, err := v2.Generate(t.Context(), l.m, &v2.Request{Model: l.model})
		if err != nil {
			t.Fatal(err)
		}
		resps = append(resps, r)
	}
	return resps, l.model
}

// v1 history as v1's agent builds it from a response (toResponseMessages).
func historyOf(parts []v2.Part) []v1.MessagePart {
	var out []v1.MessagePart
	used := map[string]string{}
	for i := range parts {
		c, ok := contentOut(&parts[i], callID(&parts[i], i, used), "")
		if !ok {
			continue
		}
		switch c := c.(type) {
		case v1.TextContent:
			out = append(out, v1.TextPart{Text: c.Text, ProviderOptions: v1.ProviderOptions(c.ProviderMetadata)})
		case v1.ReasoningContent:
			out = append(out, v1.ReasoningPart{Text: c.Text, ProviderOptions: v1.ProviderOptions(c.ProviderMetadata)})
		case v1.ToolCallContent:
			out = append(out, v1.ToolCallPart{ToolCallID: c.ToolCallID, ToolName: c.ToolName, Input: c.Input, ProviderExecuted: c.ProviderExecuted, ProviderOptions: v1.ProviderOptions(c.ProviderMetadata)})
		}
	}
	return out
}

// TestRoundTrip: every recorded response survives v2 -> v1 -> v2 exactly
// through the carrier, and its reasoning survives through v1's own typed
// metadata alone (the carrier removed, as after Crush stores it).
func TestRoundTrip(t *testing.T) {
	for _, rc := range reasoning {
		t.Run(rc.suite+"/"+rc.model+"/"+rc.name, func(t *testing.T) {
			resps, model := replayed(t, rc.target, rc.name)
			typed := 0
			for _, r := range resps {
				for _, strip := range []bool{false, true} {
					names := map[string]string{}
					for i, p := range historyOf(r.Message.Parts) {
						if strip && r.Message.Parts[i].Kind == v2.PartProvider {
							continue // carrier only
						}
						if strip {
							opts := maps.Clone(p.Options())
							delete(opts, carrierKey)
							p = withOptions(p, opts)
						}
						got, ok, err := (&conv{model: model, names: names}).part(p)
						want := r.Message.Parts[i]
						if err != nil || !ok {
							t.Fatalf("part %d: %v %v", i, ok, err)
						}
						switch {
						case !strip:
						case want.Kind == v2.PartReasoning && rc.api != "chatcompletions":
							typed++
							w, g := want.Reasoning, got.Reasoning
							if g.Text != w.Text || string(g.Signature) != string(w.Signature) || string(g.Encrypted) != string(w.Encrypted) || g.Producer != v2.ProducerOf(rc.api, model) {
								t.Errorf("typed part %d:\n got %+v\nwant %+v", i, g, w)
							}
							continue
						}
						if strip {
							// v1's typed parts carry neither annotations nor
							// ItemID; only the carrier (stripped here) does.
							switch want.Kind {
							case v2.PartText:
								p := want
								p.Annotations = nil
								want = p
							case v2.PartToolCall:
								p, c := want, *want.ToolCall
								c.ItemID = ""
								p.ToolCall = &c
								want = p
							}
						}
						if want.Kind == v2.PartReasoning {
							want.Reasoning.Producer = got.Reasoning.Producer // chat completions reasoning has no v1 type
						}
						if !reflect.DeepEqual(got, want) {
							t.Errorf("part %d strip=%v:\n got %+v\nwant %+v", i, strip, got, want)
						}
					}
				}
			}
			if rc.api != "chatcompletions" && strings.HasPrefix(rc.name, "thinking") && typed == 0 {
				t.Error("no reasoning crossed through typed metadata")
			}
		})
	}
}

func withOptions(p v1.MessagePart, opts v1.ProviderOptions) v1.MessagePart {
	switch p := p.(type) {
	case v1.TextPart:
		p.ProviderOptions = opts
		return p
	case v1.ReasoningPart:
		p.ProviderOptions = opts
		return p
	case v1.ToolCallPart:
		p.ProviderOptions = opts
		return p
	}
	return p
}

// TestTypedMetadata: the metadata on a v1 stream's reasoning is the type
// v1's provider packages define, so Crush's assertions keep working.
func TestTypedMetadata(t *testing.T) {
	check := func(tg target, name string, assert func(v1.ProviderMetadata) bool) {
		t.Run(tg.suite, func(t *testing.T) {
			lm, _, _ := tg.open(t, name, WithPrepare(thinking))
			s, err := lm.Stream(t.Context(), v1.Call{Prompt: v1.Prompt{v1.NewUserMessage("hi")}})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for p := range s {
				if p.Type == v1.StreamPartTypeError {
					t.Fatal(p.Error)
				}
				if p.Type == v1.StreamPartTypeReasoningEnd && assert(p.ProviderMetadata) {
					n++
				}
			}
			if n == 0 {
				t.Error("no reasoning end with typed metadata")
			}
		})
	}
	check(target{"TestAnthropicThinking", "claude-sonnet-4", "messages", "anthropic"}, "thinking-streaming", func(m v1.ProviderMetadata) bool {
		a, ok := m[anthropic.Name].(*anthropic.ReasoningOptionMetadata)
		return ok && a.Signature != ""
	})
	check(target{"TestGoogleThinking", "gemini-3-pro-preview", "generatecontent", "google"}, "thinking-streaming", func(m v1.ProviderMetadata) bool {
		g, ok := m[google.Name].(*google.ReasoningMetadata)
		return ok && g.Signature != ""
	})
	check(target{"TestOpenAIResponsesWithSummaryThinking", "openai-gpt-5", "responses", "openai"}, "thinking-streaming", func(m v1.ProviderMetadata) bool {
		o, ok := m[openai.Name].(*openai.ResponsesReasoningMetadata)
		return ok && o.ItemID != ""
	})
}

// TestAgentThinking is v1's testThinking through the bridge: the agent
// stores reasoning with the metadata the bridge gave it and sends it back
// on the next step. For Anthropic the second request is held to the recording.
func TestAgentThinking(t *testing.T) {
	weather := v1.NewAgentTool("weather", "Get weather information for a location",
		func(ctx context.Context, in weatherInput, _ v1.ToolCall) (v1.ToolResponse, error) {
			return v1.NewTextResponse("40 C"), nil
		})
	for _, rc := range reasoning {
		if rc.name == "generate" {
			continue
		}
		t.Run(rc.suite+"/"+rc.model+"/"+rc.name, func(t *testing.T) {
			lm, rp, is := rc.open(t, rc.name, WithPrepare(thinking))
			agent := v1.NewAgent(lm, v1.WithSystemPrompt("You are a helpful assistant"), v1.WithTools(weather))
			opts := v1.ProviderOptions{anthropic.Name: &anthropic.ProviderOptions{Thinking: &anthropic.ThinkingProviderOption{BudgetTokens: 4000}}}
			var res *v1.AgentResult
			var err error
			if strings.HasSuffix(rc.name, "streaming") {
				res, err = agent.Stream(t.Context(), v1.AgentStreamCall{Prompt: "What's the weather in Florence, Italy?", ProviderOptions: opts})
			} else {
				res, err = agent.Generate(t.Context(), v1.AgentCall{Prompt: "What's the weather in Florence, Italy?", ProviderOptions: opts})
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Response.Content.Text(); !strings.Contains(got, "Florence") || !strings.Contains(got, "40") {
				t.Errorf("unexpected response %q", got)
			}
			reasoned := 0
			for _, step := range res.Steps {
				for _, c := range step.Content {
					if _, ok := c.(v1.ReasoningContent); ok {
						reasoned++
					}
				}
			}
			if reasoned == 0 && rc.suite != "TestOpenAICompatibleThinking" {
				t.Error("no reasoning in the steps")
			}
			if rc.api == "messages" && !strings.Contains(rc.suite, "WithCacheControl") {
				for i := range is {
					for _, d := range cassette.BodyDiff(rp.Sent[i], []byte(is[i].Request.Body), "tool_choice", "stream") {
						t.Errorf("request %d: %s", i, d)
					}
				}
			}
		})
	}
}
