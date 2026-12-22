# Fantasy

<p>
  <img width="475" alt="The Charm Fantasy logo" src="https://github.com/user-attachments/assets/b22c5862-792a-44c1-bc98-55a2e46c8fb9" /><br>
  <a href="https://github.com/charmbracelet/fantasy/releases"><img src="https://img.shields.io/github/release/charmbracelet/fantasy.svg" alt="Latest Release"></a>
  <a href="https://pkg.go.dev/charm.land/fantasy/v2?tab=doc"><img src="https://godoc.org/charm.land/fantasy/v2?status.svg" alt="GoDoc"></a>
  <a href="https://github.com/charmbracelet/fantasy/actions"><img src="https://github.com/charmbracelet/fantasy/actions/workflows/build.yml/badge.svg?branch=main" alt="Build Status"></a>
</p>

Build AI agents with Go. Multi-provider, multi-model, one API.

1. Choose a wire API and a provider
2. Add some tools
3. Compile to native machine code and let it rip

```go
import (
	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/openrouter"
	"charm.land/fantasy/v2/agent"
)

// Choose your fave provider.
model := openrouter.New(os.Getenv("OPENROUTER_API_KEY"))

// Make your own tools.
type dogQuery struct {
	Neighborhood string `json:"neighborhood"`
}

cuteDogTool := agent.NewTool("cute_dog_tool", "Provide up-to-date info on cute dogs.",
	func(ctx context.Context, q dogQuery) (string, error) {
		return fetchCuteDogInfo(ctx, q.Neighborhood)
	})

// Equip your agent.
a := &agent.Agent{
	Model: model,
	Tools: []agent.Tool{cuteDogTool},
	Request: fantasy.Request{
		Model:  "moonshotai/kimi-k2",
		System: []fantasy.Part{fantasy.TextPart("You are a moderately helpful, dog-centric assistant.")},
	},
}

// Put that agent to work!
s := &agent.State{Messages: []fantasy.Message{
	fantasy.User("Find all the cute dogs in Silver Lake, Los Angeles."),
}}
for ev, err := range a.Run(ctx, s) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "Oof:", err)
		os.Exit(1)
	}
	if d, ok := ev.(agent.TextDelta); ok {
		fmt.Print(d.Text)
	}
}
```

## One call

```go
model := messages.New(os.Getenv("ANTHROPIC_API_KEY"))

req := &fantasy.Request{
	Model:     "claude-sonnet-4-5",
	MaxTokens: 1024,
	Messages:  []fantasy.Message{fantasy.User("Say hi to the dogs.")},
}

text, err := fantasy.Text(ctx, model, req)
if err != nil {
	return err
}
fmt.Println(text)
```

Want the whole response, or the raw stream?

```go
resp, err := fantasy.Generate(ctx, model, req) // text, tool calls, reasoning, usage, finish
if err != nil {
	return err
}
fmt.Println(resp.Text(), resp.ToolCalls())

for ev, err := range model.Stream(ctx, req) {
	if err != nil {
		return err
	}
	switch ev.Kind {
	case fantasy.EventTextDelta:
		fmt.Print(ev.Delta)
	case fantasy.EventFinish:
		fmt.Println("\n", ev.Finish)
	}
}
```

## Multi-model? Multi-provider?

Yeah! A model is a client for one wire API, and providers are thin adapters on top. Pick the API, then point it anywhere that speaks it.

```go
messages.New(key)                          // Anthropic
responses.New(key)                         // OpenAI
generatecontent.New(key)                   // Gemini
chatcompletions.New("http://localhost:11434/v1", "") // anything OpenAI-compatible

openrouter.New(key)
vercel.New(key)
azure.NewChatCompletions(endpoint, azure.APIKey(key)) // or transport.Bearer(token) for Entra ID
azure.NewResponses(endpoint, azure.APIKey(key))
hyper.New(key)
codex.New(codex.Config{AccessToken: accessToken, AccountID: accountID}) // ChatGPT sign-in

bedrock.NewMessages(region, auth)          // Claude on Bedrock
bedrock.NewConverse(region, auth)          // Nova, Llama, Mistral, DeepSeek...
bedrock.NewChatCompletions(region, auth)   // gpt-oss, Qwen
bedrock.NewResponses(region, auth)         // GPT

vertex.NewGenerateContent(project, location, auth)
vertex.NewMessages(project, location, auth)
```

API-specific knobs ride along as typed options:

```go
req := &fantasy.Request{
	Model:     "claude-sonnet-4-5",
	Messages:  msgs,
	Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh},
	Options:   []fantasy.Option{&messages.Options{Betas: []string{"interleaved-thinking-2025-05-14"}}},
}
```

Set `Client.Options` for defaults: a request's own options are laid over them field by field. Body members an API has that fantasy doesn't model go in that API's `Options.Extra`, so they never reach a model that speaks another one.

## Tools, permissions and pausing

```go
a := &agent.Agent{
	Model: model,
	Tools: tools,
	// Decide every call before it runs.
	Policy: func(ctx context.Context, call fantasy.ToolCall) agent.Decision {
		if call.Name == "rm_rf" {
			return agent.Decision{Verdict: agent.Deny, Reason: "absolutely not"}
		}
		return agent.Decision{Verdict: agent.Allow}
	},
	// Answer agent.Confirm from inside a tool.
	Confirm: func(ctx context.Context, call fantasy.ToolCall, request any) error {
		return askTheHuman(ctx, request)
	},
}
```

`agent.State` is plain data. Save it as JSON, come back later, and keep going:

```go
b, _ := json.Marshal(s)
// ...later, maybe in another process...
json.Unmarshal(b, s)
for ev, err := range a.Run(ctx, s) { /* picks up where it left off */ }
```

## Structured output

```go
type Dog struct {
	Name  string `json:"name"`
	Breed string `json:"breed"`
}

res, err := object.Generate[Dog](ctx, model, object.Call{
	Request: fantasy.Request{
		Model:    "gemini-3.1-flash-lite",
		Messages: []fantasy.Message{fantasy.User("Describe a cute dog.")},
	},
	Name:    "dog",
	Retries: 1, // ask once more if the reply does not fit
})
// res.Object is a Dog; res.Raw is the model's exact JSON; res.Usage sums all attempts.
```

Want progressive partials as they arrive, or a runtime schema with no Go struct?

```go
stream := object.Stream[Dog](ctx, model, call)
for partial, err := range stream.Partial() { /* progressively filled Dog */ }
final, err := stream.Result()

val, err := object.GenerateValue(ctx, model, object.Call{Request: *req, Schema: runtimeSchema})
```

## Server-direction codecs

Every wire API package (`chatcompletions`, `messages`, `responses`, `generatecontent`, `converse`) also runs in reverse for gateways, with the same functions: `DecodeRequest` reads a request, and `WriteStream`, `WriteResponse` and `WriteError` answer it. Decode in one API, stream from a model that speaks another:

```go
d, err := chatcompletions.DecodeRequest(body)
if err != nil {
	chatcompletions.WriteError(w, err)
	return
}
d.SetModel("upstream-model") // and keep the reasoning in the history replayable
d.DropUnmodeled("metadata")  // forward no other member the codec does not model, e.g. "models"

opts := chatcompletions.EncodeOptions{Model: "my-model"} // what the client sees
if !d.Stream {
	resp, err := fantasy.Generate(ctx, upstream, d.Request)
	if err != nil {
		chatcompletions.WriteError(w, err)
		return
	}
	chatcompletions.WriteResponse(w, resp, opts)
	return
}

if d.IncludeUsage {
	opts.Usage = chatcompletions.UsageTrailing
}
resp, err := chatcompletions.WriteStream(w, upstream.Stream(ctx, d.Request), opts)
if resp != nil {
	bill(resp.Usage) // also when err cut the reply short
}
```

`WriteStream` commits the 200 only once the model produces output, so an upstream that answers 429 reaches the client as a 429 with its `Retry-After`. An error after that becomes the API's error frame, and is returned with the response so far. `d.Unmodeled()` lists what `DropUnmodeled` would drop; built-in tools that `responses` and `generatecontent` model are typed, in `Options.Tools`, and stay.

`generatecontent` and `converse` carry the model in the URL path, so theirs is `DecodeRequest(model, body)`, and the path says whether to stream. `converse.WriteStream` writes AWS's binary event stream itself. Outside `net/http`, use what these are built on: `NewStreamEncoder`, `EncodeResponse` and `EncodeError`.

## Optional integrations and separate modules

The root module is stdlib-only except for four optional integration packages. Each links its third-party dependencies only when imported, so a program that never imports one pays nothing for it:

- `adapters/bedrock/awsauth` — AWS SigV4 credential loading (`aws-sdk-go-v2`)
- `adapters/vertex/googleauth` — Google ADC token source (`golang.org/x/oauth2`)
- `transport/brotli` — Brotli and RFC 9842 shared-dictionary request compression (`go-brrr`)
- `modelcatalog` — maps a Charm Catwalk v3 catalog onto `fantasy.ReasoningConfig` and `transport.Client.Compress` (`catwalk/v3`)

`v1compat` — implements v1 `fantasy.LanguageModel` over a v2 `fantasy.Model` — is a separate nested module (`charm.land/fantasy/v1compat`), because it requires fantasy v1 and the v2 module must never depend on it.

## Middleware

A model is one method, so wrapping one is easy:

```go
model = fantasy.Wrap(model,
	fantasy.WithRetry(fantasy.RetryPolicy{
		Attempts: 4,
		// Each attempt gets its own timer, so a stalled one is retried.
		IdleTimeout: fantasy.IdleTimeout{First: 5 * time.Minute, Between: 30 * time.Second},
	}),
)
```

Errors are typed, so you can branch on what went wrong:

```go
switch fantasy.KindOf(err) {
case fantasy.ErrRateLimit, fantasy.ErrOverloaded:
	// back off
case fantasy.ErrContextOverflow:
	// summarize and try again
}
```

## Testing

```go
model := &fantasytest.Fake{Turns: []fantasytest.Turn{
	{Parts: []fantasy.Part{fantasy.TextPart("woof")}},
}}
```

## Whatcha think?

We’d love to hear your thoughts on this project. Need help? We gotchu. You can find us on:

- [Slack](https://charm.land/slack)
- [Discord][discord]
- [Twitter](https://twitter.com/charmcli)
- [The Fediverse](https://mastodon.social/@charmcli)
- [Bluesky](https://bsky.app/profile/charm.land)

[discord]: https://charm.land/discord

---

Part of [Charm](https://charm.land).

<a href="https://charm.land/"><img alt="The Charm logo" src="https://stuff.charm.sh/charm-banner-next.jpg" width="400"></a>

Charm热爱开源 • Charm loves open source
