// Package vercel runs models through Vercel AI Gateway's Chat Completions
// API. Models are named "vendor/model", e.g. "anthropic/claude-sonnet-4".
//
// Like OpenRouter, the gateway streams reasoning_details, which become
// reasoning parts that replay to the same model, and reports usage.cost as
// Usage.CostUSD. Claude prompts get cache_control from Part.Cache and
// ToolSpec.Cache.
package vercel

import (
	"cmp"
	"context"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/gateway"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/transport"
)

const (
	// DefaultBaseURL is the gateway's API base URL.
	DefaultBaseURL = "https://ai-gateway.vercel.sh/v1"
	// EnvAPIKey is the conventional variable for the key.
	EnvAPIKey = "AI_GATEWAY_API_KEY"
	// Name is the provider's name, the Options API name and the gateway
	// in reasoning Producers: "vercel/<format>:<model>".
	Name = "vercel"
)

// New returns a client for the gateway authorized with apiKey. An empty
// apiKey sends no Authorization header.
func New(apiKey string) *chatcompletions.Client {
	return &chatcompletions.Client{
		Transport: transport.Client{BaseURL: DefaultBaseURL, Auth: transport.Bearer(apiKey)},
		Adapter:   Adapter(nil),
	}
}

// Reasoning formats: the reasoning_details format of each vendor family,
// the part of a Producer between the gateway and the model. Other
// formats pass through as the gateway names them.
const (
	FormatAnthropic = gateway.FormatAnthropic // Claude: text with signatures
	FormatOpenAI    = gateway.FormatOpenAI    // OpenAI: summaries, encrypted items
	FormatXAI       = gateway.FormatXAI       // xAI: summaries, encrypted items
	FormatGemini    = gateway.FormatGemini    // Gemini: thought signatures
	// FormatUnknown marks reasoning read from the plain reasoning fields.
	FormatUnknown = gateway.FormatUnknown
)

// Producer is the fantasy.Reasoning.Producer of reasoning this gateway
// returned in format for model; such reasoning is replayed only to the
// same model through the same gateway. format must be one of the exported
// Format* constants: it is a Producer part, so ":" and "#" in it are
// written as "_", as the decoder reads them, rather than splitting the
// Producer.
func Producer(format, model string) string { return gateway.Producer(Name, format, model) }

// Adapter returns the gateway hooks, for clients built by hand. defaults,
// which may be nil, apply to every request; a request's own *Options are laid
// over them as chatcompletions.Client.Options describes.
func Adapter(defaults *Options) chatcompletions.Adapter {
	return chatcompletions.Adapter{
		Name: Name,
		Prepare: func(_ context.Context, c *chatcompletions.Call) error {
			options(c.Src, defaults).apply(c.Request, c.Src.Reasoning)
			gateway.Prepare(c.Src, c.Request)
			return nil
		},
		Hooks: func(req *fantasy.Request) chatcompletions.Hooks { return gateway.Hooks(Name, req) },
	}
}

// Options are AI Gateway request settings: put one in fantasy.Request.Options,
// or pass Adapter the defaults it is laid over. They ride beside a
// *chatcompletions.Options, whose Extra holds any other body member and wins
// over one these set.
type Options struct {
	// Gateway is providerOptions.gateway: routing and fallbacks.
	Gateway *Gateway
	// Reasoning replaces the reasoning object derived from
	// fantasy.Request.Reasoning.
	Reasoning *Reasoning
}

// API implements fantasy.Option.
func (*Options) API() string { return Name }

// Gateway routes the request.
type Gateway struct {
	Order             []string // provider slugs to try in order
	Only              []string // provider slugs to allow
	Models            []string // fallback models, tried in order
	ZeroDataRetention *bool
}

// Reasoning is the gateway's reasoning object. Set Effort or MaxTokens.
type Reasoning struct {
	Effort    string // "none", "minimal", "low", "medium", "high" or "xhigh"
	MaxTokens int
	Exclude   bool // think, but leave reasoning out of the response
	Enabled   *bool
}

// options returns defaults with the request's own *Options laid over them
// (wire.Options).
func options(r *fantasy.Request, defaults *Options) *Options {
	return wire.Options(r, defaults, func(own, defaults *Options) {
		own.Gateway = cmp.Or(own.Gateway, defaults.Gateway)
		own.Reasoning = cmp.Or(own.Reasoning, defaults.Reasoning)
	})
}

func (o *Options) apply(w *chatcompletions.Request, rc *fantasy.ReasoningConfig) {
	// Options.Reasoning has the same fields as the gateway's object.
	gateway.ApplyReasoning(w, (*gateway.Reasoning)(o.Reasoning), rc)
	if g := o.Gateway; g != nil {
		e := jsonw.Enc{}
		po := e.Object(nil)
		if po.Name("gateway") {
			o := e.Object(nil)
			gateway.Strings(&o, &e, "order", g.Order)
			gateway.Strings(&o, &e, "only", g.Only)
			gateway.Strings(&o, &e, "models", g.Models)
			o.Bool("zeroDataRetention", g.ZeroDataRetention)
			o.End()
		}
		po.End()
		gateway.SetDefault(w, "providerOptions", e.B)
	}
}
