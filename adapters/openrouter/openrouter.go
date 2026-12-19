// Package openrouter runs models through OpenRouter's Chat Completions
// API. Models are named "vendor/model", e.g. "anthropic/claude-haiku-4.5".
//
// On top of plain chat completions it decodes reasoning_details into
// reasoning parts that replay to the same model (Anthropic signatures,
// OpenAI and xAI encrypted reasoning, Gemini thought signatures), reports
// usage.cost as Usage.CostUSD, sets cache_control on Claude prompts from
// Part.Cache and ToolSpec.Cache, and sends Options.
package openrouter

import (
	"context"
	"encoding/json/jsontext"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/gateway"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/transport"
)

const (
	// DefaultBaseURL is OpenRouter's API base URL.
	DefaultBaseURL = "https://openrouter.ai/api/v1"
	// EnvAPIKey is the conventional variable for the key.
	EnvAPIKey = "OPENROUTER_API_KEY"
	// Name is the Options API name and the gateway in reasoning
	// Producers: "openrouter/<format>:<model>".
	Name = "openrouter"
)

// New returns a client for OpenRouter authorized with apiKey. An empty
// apiKey sends no Authorization header.
func New(apiKey string) *chatcompletions.Client {
	c := &chatcompletions.Client{
		Transport: transport.Client{BaseURL: DefaultBaseURL},
		Adapter:   Adapter(nil),
	}
	if apiKey != "" {
		c.Transport.Auth = transport.Bearer(apiKey)
	}
	return c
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
func Producer(format, model string) string {
	if strings.ContainsAny(format, ":#") {
		b := []byte(format)
		for i, c := range b {
			if c == ':' || c == '#' {
				b[i] = '_'
			}
		}
		format = string(b)
	}
	return fantasy.ProducerOf(Name+"/"+format, model)
}

// Adapter returns the OpenRouter hooks, for clients built by hand.
// defaults apply to requests that carry no *Options; it may be nil. A
// request's own Options replace them whole, not field by field.
func Adapter(defaults *Options) chatcompletions.Adapter {
	return chatcompletions.Adapter{
		Prepare: func(_ context.Context, c *chatcompletions.Call) error {
			o, ok := fantasy.OptionFor[*Options](c.Src)
			if !ok {
				o = defaults
			}
			if o == nil {
				o = &Options{}
			}
			o.apply(c.Request, c.Src.Reasoning)
			gateway.Prepare(c.Src, c.Request)
			return nil
		},
		Hooks: func(req *fantasy.Request) chatcompletions.Hooks { return gateway.Hooks(Name, req) },
	}
}

// Options are OpenRouter request settings; put one in
// fantasy.Request.Options; a request's own Options replace the client's
// defaults whole, not field by field. Members set in Request.Extra win.
type Options struct {
	// Provider routes the request among upstream providers.
	Provider *Provider
	// Reasoning replaces the reasoning object derived from
	// fantasy.Request.Reasoning.
	Reasoning *Reasoning
	// OmitUsage stops asking for usage accounting, which carries the cost.
	OmitUsage bool
}

// API implements fantasy.Option.
func (*Options) API() string { return Name }

// Provider is OpenRouter's provider routing.
type Provider struct {
	Order             []string // provider slugs to try in order
	AllowFallbacks    *bool
	RequireParameters *bool    // only providers that support every parameter
	DataCollection    string   // "allow" or "deny"
	ZDR               *bool    // only zero-data-retention endpoints
	Only, Ignore      []string // provider slugs to allow or skip
	Quantizations     []string // e.g. "int4", "fp8"
	Sort              string   // "price", "throughput" or "latency"
}

// Reasoning is OpenRouter's reasoning object. Set Effort or MaxTokens.
type Reasoning struct {
	Effort    string // "none", "minimal", "low", "medium", "high" or "xhigh"
	MaxTokens int
	Exclude   bool // think, but leave reasoning out of the response
	Enabled   *bool
}

func (o *Options) apply(w *chatcompletions.Request, rc *fantasy.ReasoningConfig) {
	switch r := o.Reasoning; {
	case r != nil:
		gateway.SetReasoning(w, gateway.Reasoning{Effort: r.Effort, MaxTokens: r.MaxTokens, Exclude: r.Exclude, Enabled: r.Enabled})
	case rc != nil:
		gateway.SetReasoning(w, gateway.ReasoningOf(rc))
	}
	if p := o.Provider; p != nil {
		gateway.SetDefault(w, "provider", p.json())
	}
	if !o.OmitUsage {
		gateway.SetDefault(w, "usage", jsontext.Value(`{"include":true}`))
	}
}

func (p *Provider) json() jsontext.Value {
	e := jsonw.Enc{}
	o := e.Object(nil)
	gateway.Strings(&o, &e, "order", p.Order)
	o.Bool("allow_fallbacks", p.AllowFallbacks)
	o.Bool("require_parameters", p.RequireParameters)
	o.Str("data_collection", p.DataCollection)
	o.Bool("zdr", p.ZDR)
	gateway.Strings(&o, &e, "only", p.Only)
	gateway.Strings(&o, &e, "ignore", p.Ignore)
	gateway.Strings(&o, &e, "quantizations", p.Quantizations)
	o.Str("sort", p.Sort)
	o.End()
	return e.B
}
