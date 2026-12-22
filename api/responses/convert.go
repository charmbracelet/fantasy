package responses

import (
	"cmp"
	"encoding/json/jsontext"
	"maps"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
)

// minOutputTokens is the smallest max_output_tokens the API accepts; it
// answers 400 below it.
const minOutputTokens = 16

// Options are Responses API settings for a fantasy.Request. Put one in
// fantasy.Request.Options, or set Client.Options as the defaults it is laid
// over.
type Options struct {
	// SystemRole sends Request.System as an input message with this role
	// ("system" or "developer") instead of the instructions field.
	SystemRole string
	// Store asks the API to keep the response. Nil sends false: history is
	// replayed statelessly, with reasoning as encrypted_content.
	Store *bool
	// PreviousResponseID continues a stored response. The request then
	// holds only what is new: user messages, and tool results when the
	// parent ended in calls; assistant history is rejected. Store applies to
	// the new response, not the parent, so it may stay false.
	PreviousResponseID string
	// Include adds include values; reasoning.encrypted_content is added
	// automatically when reasoning is requested without Store.
	Include []string
	// ReasoningSummary is auto, concise or detailed; empty is auto when
	// Request.Reasoning is set. "none" omits it.
	ReasoningSummary string
	// Effort sets reasoning.effort, overriding Request.Reasoning's level,
	// for levels fantasy has no name for; it turns reasoning on by itself.
	Effort string
	// ReplayReasoning sends reasoning that has no encrypted content back
	// as reasoning_text, for servers that accept it (gpt-oss on vLLM,
	// Ollama). OpenAI rejects reasoning items it cannot decrypt or find.
	ReplayReasoning bool
	// Verbosity sets text.verbosity: low, medium or high.
	Verbosity string
	// StrictTools sets strict on every function tool when non-nil.
	StrictTools *bool
	// StrictOutput sets text.format.strict for Request.Output when non-nil.
	StrictOutput *bool
	// MaxToolCalls caps built-in tool calls in one response.
	MaxToolCalls int
	// User identifies the end user (user); OpenAI now prefers
	// SafetyIdentifier and PromptCacheKey for its two uses.
	User string
	// SafetyIdentifier is a stable id for the end user, for abuse
	// detection (safety_identifier).
	SafetyIdentifier string
	// PromptCacheKey groups requests that share a prefix, improving cache
	// hits (prompt_cache_key).
	PromptCacheKey string
	// ServiceTier picks the processing tier: auto, default, flex or
	// priority (service_tier).
	ServiceTier string
	// Tools are sent verbatim after the request's function tools: built-in
	// tools such as {Type: "web_search"}.
	Tools []Tool
	// Extra holds top-level body members this package does not model, by
	// name. A member here replaces a modeled one of the same name, "model"
	// and "input" included.
	Extra map[string]jsontext.Value
}

// API implements fantasy.Option.
func (*Options) API() string { return API }

// invalid reports a request the API cannot express; the server codecs
// call it too.
func invalid(param, msg string) *fantasy.Error { return wire.Invalid(API, param, msg) }

// options returns defaults with the request's own *Options laid over them
// (wire.Options).
func options(r *fantasy.Request, defaults *Options) *Options {
	return wire.Options(r, defaults, func(own, defaults *Options) {
		// Extra first: it reads which fields the request itself set.
		own.Extra = wire.MergeExtra(own.Extra, defaults.Extra,
			wire.Typed(own.Store != nil, "store"),
			wire.Typed(own.PreviousResponseID != "", "previous_response_id"),
			wire.Typed(own.Include != nil, "include"),
			wire.Typed(own.Effort != "" || own.ReasoningSummary != "" && (r.Reasoning != nil || defaults.Effort != ""), "reasoning"),
			wire.Typed(own.Verbosity != "" || own.StrictOutput != nil && r.Output != nil, "text"),
			wire.Typed(own.MaxToolCalls != 0, "max_tool_calls"),
			wire.Typed(own.User != "", "user"),
			wire.Typed(own.SafetyIdentifier != "", "safety_identifier"),
			wire.Typed(own.PromptCacheKey != "", "prompt_cache_key"),
			wire.Typed(own.ServiceTier != "", "service_tier"),
			wire.Typed(own.Tools != nil || own.StrictTools != nil && len(r.Tools) > 0, "tools"))
		own.SystemRole = cmp.Or(own.SystemRole, defaults.SystemRole)
		own.Store = cmp.Or(own.Store, defaults.Store)
		own.PreviousResponseID = cmp.Or(own.PreviousResponseID, defaults.PreviousResponseID)
		if own.Include == nil {
			own.Include = defaults.Include
		}
		own.ReasoningSummary = cmp.Or(own.ReasoningSummary, defaults.ReasoningSummary)
		own.Effort = cmp.Or(own.Effort, defaults.Effort)
		own.ReplayReasoning = own.ReplayReasoning || defaults.ReplayReasoning
		own.Verbosity = cmp.Or(own.Verbosity, defaults.Verbosity)
		own.StrictTools = cmp.Or(own.StrictTools, defaults.StrictTools)
		own.StrictOutput = cmp.Or(own.StrictOutput, defaults.StrictOutput)
		own.MaxToolCalls = cmp.Or(own.MaxToolCalls, defaults.MaxToolCalls)
		own.User = cmp.Or(own.User, defaults.User)
		own.SafetyIdentifier = cmp.Or(own.SafetyIdentifier, defaults.SafetyIdentifier)
		own.PromptCacheKey = cmp.Or(own.PromptCacheKey, defaults.PromptCacheKey)
		own.ServiceTier = cmp.Or(own.ServiceTier, defaults.ServiceTier)
		if own.Tools == nil {
			own.Tools = defaults.Tools
		}
	})
}

// NewRequest converts r to a wire request, with r's own *Options laid over
// opts (which may be nil), as over Client.Options. Stream is left false;
// Client sets it. Messages of the zero Role and parts of the zero PartKind
// (names this version could not decode) are skipped.
func NewRequest(r *fantasy.Request, opts *Options) (*Request, error) {
	opts = options(r, opts)
	if err := wire.CheckReasoning(API, r); err != nil {
		return nil, err
	}
	if len(r.Stop) > 0 {
		return nil, invalid("stop", "the Responses API has no stop sequences")
	}
	if r.TopK != nil {
		return nil, invalid("top_k", "the Responses API has no top_k")
	}
	if r.MaxTokens != 0 && r.MaxTokens < minOutputTokens {
		return nil, invalid("max_output_tokens", "max_output_tokens must be at least "+strconv.Itoa(minOutputTokens)+", the API's minimum")
	}
	store := opts.Store != nil && *opts.Store
	if v, ok := opts.Extra["store"]; ok {
		// An Extra override decides the replay policy too, so body and history agree.
		store = strings.TrimSpace(string(v)) == "true"
	}
	w := &Request{
		Model:              r.Model,
		MaxOutputTokens:    r.MaxTokens,
		MaxToolCalls:       opts.MaxToolCalls,
		Temperature:        r.Temperature,
		TopP:               r.TopP,
		ParallelToolCalls:  r.ParallelToolCalls,
		Store:              &store,
		PreviousResponseID: opts.PreviousResponseID,
		User:               opts.User,
		SafetyIdentifier:   opts.SafetyIdentifier,
		PromptCacheKey:     opts.PromptCacheKey,
		ServiceTier:        opts.ServiceTier,
		Include:            append([]string(nil), opts.Include...),
		Extra:              maps.Clone(opts.Extra),
	}
	if w.PreviousResponseID != "" {
		// The parent holds the history; replaying assistant turns would
		// duplicate it. Tool results answer a parent that ended in calls.
		for _, m := range r.Messages {
			if m.Role == fantasy.RoleAssistant {
				return nil, invalid("previous_response_id", "previous_response_id replaces history: send only new user and tool messages")
			}
		}
	}
	if err := system(w, r.System, opts.SystemRole); err != nil {
		return nil, err
	}
	c := converter{w: w, model: r.Model, store: store, text: opts.ReplayReasoning}
	for i := range r.Messages {
		if err := c.message(&r.Messages[i]); err != nil {
			return nil, err
		}
	}
	c.flushMedia()
	for _, t := range r.Tools {
		w.Tools = append(w.Tools, Tool{Type: "function", Name: t.Name, Description: t.Description, Parameters: t.Schema, Strict: opts.StrictTools, Extra: maps.Clone(t.Extra)})
	}
	w.Tools = append(w.Tools, opts.Tools...)
	if err := toolChoice(w, r.ToolChoice); err != nil {
		return nil, err
	}
	reasoning(w, r.Reasoning, opts, store)
	if o := r.Output; o != nil || opts.Verbosity != "" {
		w.Text = &Text{Verbosity: opts.Verbosity}
		if o != nil {
			name := o.Name
			if name == "" {
				name = "response"
			}
			w.Text.Format = &Format{Type: "json_schema", Name: name, Schema: o.Schema, Strict: opts.StrictOutput}
		}
	}
	return w, nil
}

// reasoning sets reasoning and include from the effective config:
// Request.Reasoning with Options.Effort overriding its level. Reasoning
// that is on gets a summary, and without Store its encrypted content, so
// stateless replay has something to send back.
func reasoning(w *Request, rc *fantasy.ReasoningConfig, opts *Options, store bool) {
	if rc == nil && opts.Effort == "" {
		return
	}
	level := opts.Effort
	if level == "" {
		level = effort(rc.Effort)
	}
	w.Reasoning = &Reasoning{Effort: level, Summary: opts.ReasoningSummary}
	if w.Reasoning.Summary == "none" {
		w.Reasoning.Summary = "" // omitted, whatever the level
	}
	if level == "none" {
		return
	}
	if w.Reasoning.Summary == "" && opts.ReasoningSummary == "" {
		w.Reasoning.Summary = "auto"
	}
	if !store && !hasString(w.Include, includeEncryptedReasoning) {
		w.Include = append(w.Include, includeEncryptedReasoning)
	}
}

func hasString(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// effort maps a fantasy.Effort to reasoning.effort (wire.OpenAIEffort).
func effort(e fantasy.Effort) string { return wire.OpenAIEffort(e) }

func toolChoice(w *Request, c fantasy.ToolChoice) error {
	switch c.Mode {
	case fantasy.ToolAuto:
		if len(w.Tools) > 0 {
			w.ToolChoice = &ToolChoice{Mode: "auto"}
		}
	case fantasy.ToolNone:
		w.ToolChoice = &ToolChoice{Mode: "none"}
	case fantasy.ToolRequired:
		w.ToolChoice = &ToolChoice{Mode: "required"}
	case fantasy.ToolNamed:
		if c.Name == "" {
			return invalid("tool_choice", "named tool choice without a name")
		}
		w.ToolChoice = &ToolChoice{Name: c.Name}
	default:
		return invalid("tool_choice", "unknown tool choice mode")
	}
	return nil
}

// system puts the system prompt in instructions, or in a leading message
// when role is set. Parts are joined by blank lines.
func system(w *Request, parts []fantasy.Part, role string) error {
	var b strings.Builder
	for i := range parts {
		p := &parts[i]
		if p.Kind == 0 {
			continue
		}
		if p.Kind != fantasy.PartText {
			return invalid("instructions", "system parts must be text, got "+p.Kind.String())
		}
		if p.Text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(p.Text)
	}
	switch {
	case b.Len() == 0:
	case role == "":
		w.Instructions = b.String()
	default:
		w.Input = append(w.Input, Item{Role: role, Content: Content{Text: b.String()}})
	}
	return nil
}

type converter struct {
	w     *Request
	model string
	store bool
	text  bool            // Options.ReplayReasoning
	seen  map[string]bool // reasoning item ids already replayed
	// media holds tool-result files; a user message carrying them follows
	// the run of function_call_output items.
	media []ContentPart
}

func (c *converter) add(it Item) { c.w.Input = append(c.w.Input, it) }

func (c *converter) flushMedia() {
	if len(c.media) > 0 {
		c.add(Item{Role: "user", Content: Content{Parts: c.media}})
		c.media = nil
	}
}

func (c *converter) message(m *fantasy.Message) error {
	if m.Role == 0 {
		return nil // unknown: never guess it was the user
	}
	if m.Role != fantasy.RoleTool {
		c.flushMedia()
	}
	switch m.Role {
	case fantasy.RoleUser:
		return c.user(m)
	case fantasy.RoleAssistant:
		return c.assistant(m)
	case fantasy.RoleTool:
		for i := range m.Parts {
			p := &m.Parts[i]
			if p.Kind == 0 {
				continue
			}
			if p.Kind != fantasy.PartToolResult || p.ToolResult == nil {
				return invalid("input", "tool messages can only hold tool results, got "+p.Kind.String())
			}
			if err := c.toolResult(p.ToolResult); err != nil {
				return err
			}
		}
		return nil
	}
	return invalid("input", "unknown role "+m.Role.String())
}

func (c *converter) user(m *fantasy.Message) error {
	parts := make([]ContentPart, 0, len(m.Parts))
	for i := range m.Parts {
		p := &m.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			if p.Text != "" {
				parts = append(parts, ContentPart{Type: PartInputText, Text: p.Text})
			}
		case fantasy.PartFile:
			fp, err := filePart(p.File)
			if err != nil {
				return err
			}
			parts = append(parts, fp)
		case fantasy.PartToolResult:
			if p.ToolResult != nil { // tolerate results filed under the user role
				if err := c.toolResult(p.ToolResult); err != nil {
					return err
				}
			}
		case 0: // unknown kind
		default:
			return invalid("input", "user messages cannot hold "+p.Kind.String()+" parts")
		}
	}
	if len(parts) > 0 {
		c.flushMedia()
		c.add(Item{Role: "user", Content: Content{Parts: parts}})
	}
	return nil
}

// assistant replays parts as output items in their original order, which
// keeps each reasoning item directly before the call or message it led to.
func (c *converter) assistant(m *fantasy.Message) error {
	for i := range m.Parts {
		p := &m.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			if p.Text != "" {
				c.add(Item{Type: ItemMessage, Role: "assistant", Content: Content{Parts: []ContentPart{{Type: PartOutputText, Text: p.Text}}}})
			}
		case fantasy.PartReasoning:
			if p.Reasoning != nil {
				c.reasoning(p.Reasoning)
			}
		case fantasy.PartToolCall:
			tc := p.ToolCall
			if tc == nil {
				continue
			}
			c.add(Item{Type: ItemFunctionCall, CallID: tc.ID, Name: tc.Name, Arguments: arguments(tc)})
		case fantasy.PartProvider:
			pv := p.Provider
			if pv != nil && pv.From(API, c.model) && pv.Data.Kind() == '{' && pv.Data.IsValid() {
				c.add(Item{Type: pv.Type, Raw: pv.Data})
			}
		case fantasy.PartFile:
			return invalid("input", "assistant messages cannot contain files")
		case 0: // unknown kind
		default:
			return invalid("input", "assistant messages cannot hold "+p.Kind.String()+" parts")
		}
	}
	return nil
}

// reasoning replays r only to the model that produced it, each item
// once, in place. Without Store only encrypted reasoning can go back: an
// unstored item id alone is "not found".
func (c *converter) reasoning(r *fantasy.Reasoning) {
	if !r.From(API, c.model) {
		return
	}
	id := r.ID
	it := Item{Type: ItemReasoning, ID: id, Summary: []ContentPart{}}
	switch {
	case len(r.Encrypted) > 0:
		it.EncryptedContent = string(r.Encrypted)
		if r.Text != "" {
			it.Summary = []ContentPart{{Type: PartSummaryText, Text: r.Text}}
		}
	case c.store && id != "":
		// The API resolves a stored item by id.
	case c.text && r.Text != "":
		// Open-weight servers (gpt-oss) take raw reasoning back as content.
		it.ID = ""
		it.Content = Content{Parts: []ContentPart{{Type: PartReasoningText, Text: r.Text}}}
	default:
		return
	}
	if it.ID != "" {
		if c.seen[it.ID] {
			return // the API rejects duplicate item ids
		}
		if c.seen == nil {
			c.seen = map[string]bool{}
		}
		c.seen[it.ID] = true
	}
	c.add(it)
}

// arguments returns a call's arguments as the model sent them; a cut-off
// call (Invalid) goes back as its partial text, "{}" when there is none.
// The server codecs call it too.
func arguments(tc *fantasy.ToolCall) string { return wire.ToolArguments(tc) }

// toolResult sends the text as function_call_output; files, which the
// output string cannot carry, follow in a user message.
func (c *converter) toolResult(tr *fantasy.ToolResult) error {
	if len(tr.Parts) == 1 && tr.Parts[0].Kind == fantasy.PartText {
		c.add(Item{Type: ItemFunctionCallOutput, CallID: tr.CallID, Output: Content{Text: tr.Parts[0].Text}})
		return nil
	}
	var text strings.Builder
	files := 0
	for i := range tr.Parts {
		p := &tr.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			if text.Len() > 0 {
				text.WriteByte('\n')
			}
			text.WriteString(p.Text)
		case fantasy.PartFile:
			fp, err := filePart(p.File)
			if err != nil {
				return err
			}
			c.media = append(c.media, fp)
			files++
		case 0: // unknown kind
		default:
			return invalid("input", "tool results cannot hold "+p.Kind.String()+" parts")
		}
	}
	out := text.String()
	if out == "" && files > 0 {
		out = "The tool returned files; see the following user message."
	}
	c.add(Item{Type: ItemFunctionCallOutput, CallID: tr.CallID, Output: Content{Text: out}})
	return nil
}

// filePart maps images to input_image, PDFs to input_file and text/* to
// input_text. The image's detail hint and a file's name go with them: the
// decoder reads both back into File.Detail and File.Name.
func filePart(f *fantasy.File) (ContentPart, error) {
	if f == nil {
		return ContentPart{}, invalid("input", "file part without a file")
	}
	mt := f.MediaType
	switch {
	case strings.HasPrefix(mt, "image/"):
		u := f.URL
		if u == "" {
			u = dataURI(mt, f.Data)
		}
		return ContentPart{Type: PartInputImage, ImageURL: u, Detail: f.Detail}, nil
	case mt == "application/pdf":
		if f.URL != "" {
			return ContentPart{Type: PartInputFile, FileURL: f.URL, Filename: f.Name}, nil
		}
		name := f.Name
		if name == "" {
			name = "document.pdf"
		}
		return ContentPart{Type: PartInputFile, FileData: dataURI(mt, f.Data), Filename: name}, nil
	case strings.HasPrefix(mt, "text/") && f.URL == "":
		return ContentPart{Type: PartInputText, Text: string(f.Data)}, nil
	}
	return ContentPart{}, invalid("input", "unsupported file media type "+mt)
}

func dataURI(mt string, data []byte) string { return wire.DataURI(mt, data) }
