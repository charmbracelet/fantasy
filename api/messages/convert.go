package messages

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/fantasy/v2"
)

// DefaultMaxTokens is sent when fantasy.Request.MaxTokens is zero; the API
// requires max_tokens.
const DefaultMaxTokens = 4096

// minThinkingBudget is the smallest budget_tokens the API accepts.
const minThinkingBudget = 1024

// Options are Messages API settings for a fantasy.Request.
type Options struct {
	// Betas are sent in the anthropic-beta header.
	Betas []string
	// DisableParallelToolUse limits the model to one tool call per turn.
	DisableParallelToolUse bool
	// AdaptiveThinking sends thinking type "adaptive" with
	// output_config.effort instead of a token budget; newer models require it.
	AdaptiveThinking bool
	// ThinkingDisplay is "summarized" or "omitted"; empty is the model default.
	ThinkingDisplay string
	// UserID is sent as metadata.user_id.
	UserID string
	// Tools are sent verbatim after the request's tools: server tools such
	// as {"type":"web_search_20250305","name":"web_search"}.
	Tools []Tool
}

func (*Options) API() string { return API }

// effortBudget is the one place a fantasy.Effort becomes Anthropic thinking
// tokens. EffortDefault means the caller asked for reasoning without a level.
func effortBudget(e fantasy.Effort) int {
	switch e {
	case fantasy.EffortMinimal:
		return minThinkingBudget
	case fantasy.EffortLow:
		return 2048
	case fantasy.EffortHigh:
		return 16384
	case fantasy.EffortMax:
		return 32768
	}
	return 8192 // EffortDefault, EffortMedium
}

// effortLevel maps a fantasy.Effort to output_config.effort.
func effortLevel(e fantasy.Effort) string {
	switch e {
	case fantasy.EffortMinimal, fantasy.EffortLow:
		return "low"
	case fantasy.EffortMedium:
		return "medium"
	case fantasy.EffortHigh:
		return "high"
	case fantasy.EffortMax:
		return "max"
	}
	return ""
}

// cacheControl maps a cache hint. The API offers 5m and 1h; a TTL longer
// than 5m rounds up to 1h.
func cacheControl(h *fantasy.CacheHint) *CacheControl {
	switch {
	case h == nil:
		return nil
	case h.TTL == 0:
		return &CacheControl{Type: "ephemeral"}
	case h.TTL <= 5*time.Minute:
		return &CacheControl{Type: "ephemeral", TTL: "5m"}
	}
	return &CacheControl{Type: "ephemeral", TTL: "1h"}
}

// NewRequest converts r to a wire request. Stream is left false; Client
// sets it. Reasoning is replayed only when another Messages model produced
// it, since the API rejects thinking blocks without a valid signature.
func NewRequest(r *fantasy.Request) (*Request, error) {
	opts, _ := fantasy.OptionFor[*Options](r)
	if opts == nil {
		opts = &Options{}
	}
	w := &Request{
		Model:         r.Model,
		MaxTokens:     r.MaxTokens,
		Temperature:   r.Temperature,
		TopP:          r.TopP,
		TopK:          r.TopK,
		StopSequences: r.Stop,
		Extra:         maps.Clone(r.Extra),
	}
	if opts.UserID != "" {
		w.Metadata = &Metadata{UserID: opts.UserID}
	}
	for i := range r.System {
		p := &r.System[i]
		if p.Kind != fantasy.PartText {
			return nil, invalid("system", "system parts must be text, got "+p.Kind.String())
		}
		if p.Text == "" {
			continue
		}
		w.System = append(w.System, ContentBlock{Type: BlockText, Text: p.Text, CacheControl: cacheControl(p.Cache)})
	}
	if err := convertMessages(w, r.Messages, r.Model); err != nil {
		return nil, err
	}
	for _, t := range r.Tools {
		w.Tools = append(w.Tools, Tool{Name: t.Name, Description: t.Description, InputSchema: t.Schema, CacheControl: cacheControl(t.Cache)})
	}
	w.Tools = append(w.Tools, opts.Tools...)
	if err := toolChoice(w, r.ToolChoice, opts); err != nil {
		return nil, err
	}
	if err := thinking(w, r, opts); err != nil {
		return nil, err
	}
	if r.Output != nil {
		if w.OutputConfig == nil {
			w.OutputConfig = &OutputConfig{}
		}
		w.OutputConfig.Format = &OutputFormat{Type: "json_schema", Schema: r.Output.Schema}
	}
	return w, nil
}

func toolChoice(w *Request, c fantasy.ToolChoice, opts *Options) error {
	var tc ToolChoice
	switch c.Mode {
	case fantasy.ToolAuto:
		if len(w.Tools) == 0 {
			return nil
		}
		tc.Type = "auto"
	case fantasy.ToolNone:
		w.ToolChoice = &ToolChoice{Type: "none"}
		return nil
	case fantasy.ToolRequired:
		tc.Type = "any"
	case fantasy.ToolNamed:
		if c.Name == "" {
			return invalid("tool_choice", "named tool choice without a name")
		}
		tc.Type, tc.Name = "tool", c.Name
	default:
		return invalid("tool_choice", "unknown tool choice mode")
	}
	tc.DisableParallelToolUse = opts.DisableParallelToolUse
	w.ToolChoice = &tc
	return nil
}

// thinking sets thinking, output_config.effort and max_tokens, which must
// exceed the thinking budget. With thinking on, temperature, top_p and
// top_k are dropped as v1 did, since the API rejects most values of them.
func thinking(w *Request, r *fantasy.Request, opts *Options) error {
	rc := r.Reasoning
	if w.MaxTokens == 0 {
		w.MaxTokens = DefaultMaxTokens
	}
	if rc == nil {
		return nil
	}
	if rc.Effort == fantasy.EffortNone {
		w.Thinking = &Thinking{Type: "disabled"}
		return nil
	}
	w.Temperature, w.TopP, w.TopK = nil, nil, nil
	if opts.AdaptiveThinking {
		w.Thinking = &Thinking{Type: "adaptive", Display: opts.ThinkingDisplay}
		if level := effortLevel(rc.Effort); level != "" {
			w.OutputConfig = &OutputConfig{Effort: level}
		}
		return nil
	}
	budget := rc.Budget
	if budget == 0 {
		budget = effortBudget(rc.Effort)
		if r.MaxTokens != 0 && budget >= r.MaxTokens {
			budget = max(r.MaxTokens-1, minThinkingBudget) // fit the level to the caller's cap
		}
	}
	switch {
	case r.MaxTokens == 0 && budget >= w.MaxTokens:
		w.MaxTokens = budget + DefaultMaxTokens
	case budget >= w.MaxTokens:
		return invalid("max_tokens", "max_tokens must exceed the thinking budget")
	}
	w.Thinking = &Thinking{Type: "enabled", BudgetTokens: budget, Display: opts.ThinkingDisplay}
	return nil
}

// convertMessages appends r's messages to w, merging consecutive messages
// with the same wire role as the API requires; tool results become user
// content.
func convertMessages(w *Request, msgs []fantasy.Message, model string) error {
	for i := range msgs {
		m := &msgs[i]
		role := "user"
		if m.Role == fantasy.RoleAssistant {
			role = "assistant"
		}
		var blocks Content
		if n := len(w.Messages); n > 0 && w.Messages[n-1].Role == role {
			blocks = w.Messages[n-1].Content
		}
		before := len(blocks)
		for j := range m.Parts {
			var err error
			if blocks, err = appendPart(blocks, &m.Parts[j], m.Role, model); err != nil {
				return err
			}
		}
		switch {
		case len(blocks) == before:
		case before > 0:
			w.Messages[len(w.Messages)-1].Content = blocks
		default:
			w.Messages = append(w.Messages, Message{Role: role, Content: blocks})
		}
	}
	return nil
}

func appendPart(blocks Content, p *fantasy.Part, role fantasy.Role, model string) (Content, error) {
	cc := cacheControl(p.Cache)
	switch p.Kind {
	case fantasy.PartText:
		if p.Text == "" {
			return blocks, nil // the API rejects empty text blocks
		}
		return append(blocks, ContentBlock{Type: BlockText, Text: p.Text, CacheControl: cc}), nil
	case fantasy.PartFile:
		if role == fantasy.RoleAssistant {
			return nil, invalid("messages", "assistant messages cannot contain files")
		}
		b, err := fileBlock(p.File)
		if err != nil {
			return nil, err
		}
		b.CacheControl = cc
		return append(blocks, b), nil
	case fantasy.PartReasoning:
		if role != fantasy.RoleAssistant || p.Reasoning == nil {
			return blocks, nil
		}
		b, ok, err := reasoningBlock(p.Reasoning)
		if !ok || err != nil {
			return blocks, err
		}
		b.CacheControl = cc
		return append(blocks, b), nil
	case fantasy.PartToolCall:
		c := p.ToolCall
		if c == nil || c.Provider {
			return blocks, nil // provider tool calls cannot be replayed without their results
		}
		input := c.Input
		if c.Invalid || !isObject(input) {
			input = jsontext.Value("{}") // a malformed call must still pair with its result
		}
		return append(blocks, ContentBlock{Type: BlockToolUse, ID: c.ID, Name: c.Name, Input: input, CacheControl: cc}), nil
	case fantasy.PartProvider:
		pv := p.Provider
		if role != fantasy.RoleAssistant || pv == nil || !producedBy(pv.Producer, model) || !isObject(pv.Data) {
			return blocks, nil // provider blocks are tied to the API and model that made them
		}
		raw := pv.Data
		if cc != nil {
			v, err := json.Marshal(cc)
			if err == nil {
				raw, err = setMember(raw, "cache_control", v)
			}
			if err != nil {
				return nil, invalid("messages", "provider block: "+err.Error())
			}
		}
		return append(blocks, ContentBlock{Type: pv.Type, Raw: raw}), nil
	case fantasy.PartToolResult:
		res := p.ToolResult
		if res == nil {
			return blocks, nil
		}
		b := ContentBlock{Type: BlockToolResult, ToolUseID: res.CallID, IsError: res.IsError, CacheControl: cc}
		for k := range res.Parts {
			var err error
			if b.Content, err = appendPart(b.Content, &res.Parts[k], fantasy.RoleTool, model); err != nil {
				return nil, err
			}
		}
		return append(blocks, b), nil
	}
	return nil, invalid("messages", "unsupported part kind "+p.Kind.String())
}

// reasoningBlock returns the thinking block for r, or ok false when r
// cannot be replayed to this API.
func reasoningBlock(r *fantasy.Reasoning) (b ContentBlock, ok bool, err error) {
	if !r.From(API, "") { // signed thinking is accepted across Claude models
		return b, false, nil
	}
	switch {
	case len(r.Encrypted) > 0:
		if !utf8.Valid(r.Encrypted) {
			return b, false, rejected("redacted thinking data is not valid UTF-8")
		}
		return ContentBlock{Type: BlockRedactedThinking, Data: string(r.Encrypted)}, true, nil
	case len(r.Signature) > 0:
		if !utf8.Valid(r.Signature) {
			return b, false, rejected("thinking signature is not valid UTF-8")
		}
		return ContentBlock{Type: BlockThinking, Thinking: r.Text, Signature: string(r.Signature)}, true, nil
	}
	return b, false, nil // unsigned thinking is rejected by the API
}

// rejected reports reasoning the API could never accept: JSON cannot carry
// the bytes, so they were not produced by Anthropic.
func rejected(msg string) *fantasy.Error {
	return &fantasy.Error{Kind: fantasy.ErrReasoningRejected, API: API, Param: "messages", Message: msg}
}

// producedBy reports whether producer names this API and model, with the
// same "#tag" rule as fantasy.Reasoning.From.
func producedBy(producer, model string) bool {
	r := fantasy.Reasoning{Producer: producer}
	return r.From(API, model)
}

// isObject reports whether v is a valid JSON object.
func isObject(v jsontext.Value) bool {
	return v.Kind() == '{' && v.IsValid()
}

func fileBlock(f *fantasy.File) (ContentBlock, error) {
	if f == nil {
		return ContentBlock{}, invalid("messages", "file part without a file")
	}
	src := &Source{Type: "base64", MediaType: f.MediaType}
	if f.URL != "" {
		src = &Source{Type: "url", URL: f.URL}
	} else {
		src.Data = base64.StdEncoding.EncodeToString(f.Data)
	}
	switch mt := f.MediaType; {
	case strings.HasPrefix(mt, "image/"):
		return ContentBlock{Type: BlockImage, Source: src}, nil
	case mt == "application/pdf":
		return ContentBlock{Type: BlockDocument, Source: src, Title: f.Name}, nil
	case mt == "text/plain" && f.URL == "":
		return ContentBlock{Type: BlockDocument, Source: &Source{Type: "text", MediaType: mt, Data: string(f.Data)}, Title: f.Name}, nil
	}
	return ContentBlock{}, invalid("messages", "unsupported media type "+f.MediaType)
}
