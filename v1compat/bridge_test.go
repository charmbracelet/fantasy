package v1compat

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	v1 "charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	v2 "charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/fantasytest/cassette"
)

// target is a v1 providertests model: a cassette directory and the v2 API
// that replaces the v1 provider.
type target struct{ suite, model, api, provider string }

var common = []target{
	{"TestAnthropicCommon", "claude-sonnet-4", "messages", "anthropic"},
	{"TestAnthropicCommonWithCacheControl", "claude-sonnet-4", "messages", "anthropic"},
	{"TestOpenAICommon", "openai-gpt-4o", "chatcompletions", "openai"},
	{"TestOpenAICommon", "openai-gpt-4o-mini", "chatcompletions", "openai"},
	{"TestOpenAICommon", "openai-gpt-5", "chatcompletions", "openai"},
	{"TestOpenAICommon", "openai-o4-mini", "chatcompletions", "openai"},
	{"TestOpenAICompatibleCommon", "groq-kimi-k2", "chatcompletions", "groq"},
	{"TestOpenAICompatibleCommon", "xai-grok-4-fast", "chatcompletions", "xai"},
	{"TestOpenAIResponsesCommon", "openai-gpt-4o", "responses", "openai"},
	{"TestOpenAIResponsesCommon", "openai-gpt-5", "responses", "openai"},
	{"TestGoogleCommon", "gemini-2.5-flash", "generatecontent", "google"},
	{"TestGoogleCommon", "gemini-3-pro-preview", "generatecontent", "google"},
}

func (tg target) path(name string) string {
	return filepath.Join("..", "testdata", "cassettes", tg.suite, tg.model, name+".json")
}

// recorded model ids are in the cassettes' request bodies; the bridge needs
// one only to fill Request.Model and Producers.
func modelID(is []cassette.Interaction) string {
	body := is[0].Request.Body
	if i := strings.Index(body, `"model":"`); i >= 0 {
		return strings.SplitN(body[i+9:], `"`, 2)[0]
	}
	_, after, _ := strings.Cut(is[0].Request.URL, "/models/")
	return strings.SplitN(after, ":", 2)[0]
}

// open builds the v2 client for the target over a replay of name's cassette.
func (tg target) open(t testing.TB, name string, opts ...Option) (v1.LanguageModel, *cassette.Replayer, []cassette.Interaction) {
	t.Helper()
	is, err := cassette.Load(tg.path(name))
	if err != nil {
		t.Fatal(err)
	}
	rp := cassette.NewReplayer(is)
	hc := &http.Client{Transport: rp}
	var m v2.Model
	switch tg.api {
	case "messages":
		c := messages.New("k")
		c.Transport.HTTP = hc
		m = c
	case "chatcompletions":
		c := chatcompletions.New(strings.Split(is[0].Request.URL, "/chat/completions")[0], "k")
		c.Transport.HTTP = hc
		m = c
	case "responses":
		c := responses.New("k")
		c.Transport.HTTP = hc
		m = c
	default:
		c := generatecontent.New("k")
		c.Transport.HTTP = hc
		m = c
	}
	opts = append([]Option{WithModel(modelID(is)), WithProvider(tg.provider)}, opts...)
	return LanguageModel(m, opts...), rp, is
}

// thinking is the v1 -> v2 translation a caller of the bridge writes once:
// v1 provider options carry the thinking budget, v2 has a Reasoning field.
func thinking(r *v2.Request, c v1.Call) {
	if o, ok := c.ProviderOptions[anthropic.Name].(*anthropic.ProviderOptions); ok && o.Thinking != nil {
		r.Reasoning = &v2.ReasoningConfig{Budget: int(o.Thinking.BudgetTokens)}
		return
	}
	r.Reasoning = &v2.ReasoningConfig{Effort: v2.EffortMedium}
}

type scenario struct {
	name   string
	prompt string
	system string
	// streamSystem is the system prompt v1's streaming test used, when it differs.
	streamSystem string
	tools        []v1.AgentTool
	check        func(*testing.T, *v1.AgentResult, [][]byte)
}

type weatherInput struct {
	Location string `json:"location" description:"the city"`
}
type calcInput struct {
	A int `json:"a" description:"first number"`
	B int `json:"b" description:"second number"`
}

func (sc scenario) systemFor(stream bool) string {
	if stream && sc.streamSystem != "" {
		return sc.streamSystem
	}
	return sc.system
}

func scenarios() []scenario {
	weather := v1.NewAgentTool("weather", "Get weather information for a location",
		func(ctx context.Context, in weatherInput, _ v1.ToolCall) (v1.ToolResponse, error) {
			return v1.NewTextResponse("40 C"), nil
		})
	add := v1.NewAgentTool("add", "Add two numbers",
		func(ctx context.Context, in calcInput, _ v1.ToolCall) (v1.ToolResponse, error) {
			return v1.NewTextResponse("5"), nil
		})
	mul := v1.NewAgentTool("multiply", "Multiply two numbers",
		func(ctx context.Context, in calcInput, _ v1.ToolCall) (v1.ToolResponse, error) {
			return v1.NewTextResponse("6"), nil
		})
	toolCalls := func(r *v1.AgentResult) (calls []v1.ToolCallContent) {
		for _, c := range r.Steps[0].Content {
			if tc, ok := c.(v1.ToolCallContent); ok {
				calls = append(calls, tc)
			}
		}
		return
	}
	return []scenario{
		{name: "simple", prompt: "Say hi in Portuguese", system: "You are a helpful assistant", check: func(t *testing.T, r *v1.AgentResult, _ [][]byte) {
			got := r.Response.Content.Text()
			if !slices.ContainsFunc([]string{"Oi", "oi", "Olá", "olá"}, func(s string) bool { return strings.Contains(got, s) }) {
				t.Errorf("unexpected response %q", got)
			}
		}},
		{name: "tool", prompt: "What's the weather in Florence,Italy?", system: "You are a helpful assistant", tools: []v1.AgentTool{weather}, check: func(t *testing.T, r *v1.AgentResult, sent [][]byte) {
			calls := toolCalls(r)
			if len(r.Steps) < 2 || len(calls) != 1 || calls[0].ToolName != "weather" || calls[0].Invalid {
				t.Fatalf("steps %d, calls %+v", len(r.Steps), calls)
			}
			if got := r.Response.Content.Text(); !strings.Contains(got, "Florence") || !strings.Contains(got, "40") {
				t.Errorf("unexpected response %q", got)
			}
			if !strings.Contains(string(sent[1]), "40 C") || !strings.Contains(string(sent[1]), calls[0].ToolCallID) {
				t.Errorf("tool result missing from the second request: %s", sent[1])
			}
		}},
		{name: "multi_tool", prompt: "Add and multiply the number 2 and 3", system: "You are a helpful assistant. CRITICAL: Always use both add and multiply at the same time ALWAYS.", streamSystem: "You are a helpful assistant. Always use both add and multiply at the same time.", tools: []v1.AgentTool{add, mul}, check: func(t *testing.T, r *v1.AgentResult, sent [][]byte) {
			if len(r.Steps) != 2 || len(toolCalls(r)) != 2 {
				t.Fatalf("steps %d, calls %+v", len(r.Steps), toolCalls(r))
			}
			if got := r.Response.Content.Text(); !strings.Contains(got, "5") || !strings.Contains(got, "6") {
				t.Errorf("unexpected response %q", got)
			}
		}},
	}
}

// TestAgentCassettes runs v1's providertests flows, the real v1 agent over
// the bridge over a v2 client, against v1's recorded responses.
func TestAgentCassettes(t *testing.T) {
	for _, tg := range common {
		for _, sc := range scenarios() {
			for _, stream := range []bool{false, true} {
				name := sc.name
				if stream {
					name += "_streaming"
				}
				t.Run(tg.suite+"/"+tg.model+"/"+name, func(t *testing.T) {
					if _, err := cassette.Load(tg.path(name)); err != nil {
						t.Skip("no cassette")
					}
					runAgent(t, tg, sc, name, stream, nil)
				})
			}
		}
	}
}

func runAgent(t *testing.T, tg target, sc scenario, cas string, stream bool, prep func(*v2.Request, v1.Call)) *v1.AgentResult {
	lm, rp, is := tg.open(t, cas, WithPrepare(prep))
	agent := v1.NewAgent(lm, v1.WithSystemPrompt(sc.systemFor(stream)), v1.WithTools(sc.tools...))
	var res *v1.AgentResult
	var err error
	if stream {
		res, err = agent.Stream(t.Context(), v1.AgentStreamCall{Prompt: sc.prompt, MaxOutputTokens: new(int64(4000))})
	} else {
		res, err = agent.Generate(t.Context(), v1.AgentCall{Prompt: sc.prompt, MaxOutputTokens: new(int64(4000))})
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(rp.Sent) != len(is) {
		t.Fatalf("sent %d requests, cassette has %d", len(rp.Sent), len(is))
	}
	sc.check(t, res, rp.Sent)
	return res
}

// TestAnthropicRequests holds the requests to the recordings, the way v2's
// own messages test does, so the bridge cannot pass by dropping history.
func TestAnthropicRequests(t *testing.T) {
	for _, suite := range []string{"TestAnthropicCommon", "TestAnthropicCommonWithCacheControl"} {
		tg := target{suite, "claude-sonnet-4", "messages", "anthropic"}
		for _, sc := range scenarios() {
			for _, name := range []string{sc.name, sc.name + "_streaming"} {
				t.Run(suite+"/"+name, func(t *testing.T) {
					lm, rp, is := tg.open(t, name)
					agent := v1.NewAgent(lm, v1.WithSystemPrompt(sc.systemFor(strings.HasSuffix(name, "_streaming"))), v1.WithTools(sc.tools...))
					var opts v1.ProviderOptions
					if strings.HasSuffix(suite, "WithCacheControl") {
						opts = v1.ProviderOptions{anthropic.Name: &anthropic.ProviderCacheControlOptions{CacheControl: anthropic.CacheControl{Type: "ephemeral"}}}
					}
					call := v1.AgentCall{Prompt: sc.prompt, MaxOutputTokens: new(int64(4000)), ProviderOptions: opts}
					if opts != nil { // v1's providertests mark the system message and the last two
						call.PrepareStep = func(ctx context.Context, o v1.PrepareStepFunctionOptions) (context.Context, v1.PrepareStepResult, error) {
							msgs := o.Messages
							for i := range msgs {
								msgs[i].ProviderOptions = nil
							}
							first := slices.IndexFunc(msgs, func(m v1.Message) bool { return m.Role != v1.MessageRoleSystem })
							msgs[max(first-1, 0)].ProviderOptions = opts
							for i := max(len(msgs)-2, 0); i < len(msgs); i++ {
								msgs[i].ProviderOptions = opts
							}
							return ctx, v1.PrepareStepResult{Messages: msgs}, nil
						}
					}
					var err error
					if strings.HasSuffix(name, "_streaming") {
						_, err = agent.Stream(t.Context(), v1.AgentStreamCall{Prompt: call.Prompt, MaxOutputTokens: call.MaxOutputTokens, ProviderOptions: opts, PrepareStep: call.PrepareStep})
					} else {
						_, err = agent.Generate(t.Context(), call)
					}
					if err != nil {
						t.Fatal(err)
					}
					for i := range is {
						for _, d := range cassette.BodyDiff(rp.Sent[i], []byte(is[i].Request.Body), "tool_choice", "stream") {
							t.Errorf("request %d: %s", i, d)
						}
					}
				})
			}
		}
	}
}
