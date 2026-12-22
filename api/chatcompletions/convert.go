package chatcompletions

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json/jsontext"
	"maps"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
)

// Options are chat-completions request settings. Put one in
// fantasy.Request.Options, or set Client.Options as the defaults it is laid
// over.
type Options struct {
	// MaxCompletionTokens sends MaxTokens as max_completion_tokens instead
	// of max_tokens. Set it for OpenAI's reasoning models (the o-series,
	// o1 onward, and gpt-5 and later), which answer 400 to max_tokens
	// ("Unsupported parameter: 'max_tokens' ... use 'max_completion_tokens'")
	// and count hidden reasoning tokens against the cap. Other servers
	// (vLLM, Ollama, most compatible gateways) only know max_tokens, so it
	// stays the default; the client cannot tell the models apart by name.
	MaxCompletionTokens bool
	// ReplayReasoning sends the text of reasoning from any producer back as
	// reasoning_content. Without it only reasoning this API produced for the
	// same model is replayed. Lenient servers (vLLM, llama.cpp) accept it.
	ReplayReasoning bool
	// ReasoningTags extracts reasoning the server writes inline in content
	// between tags, e.g. &Tags{Open: "<think>", Close: "</think>"}. It is
	// replayed as reasoning_content under the rules above, never as tags.
	// The server applies stop sequences to inline reasoning too, so one can
	// end the stream inside it, leaving no answer.
	ReasoningTags *Tags
	// StrictTools sets function.strict on every tool when non-nil. The wire
	// has a strict switch per tool; Options has one. When a request's
	// function tools disagree on strict, DecodeRequest keeps the raw tools
	// list in Extra["tools"], which wins over Request.Tools on encode, so
	// edits to Request.Tools do not take effect in that case.
	StrictTools *bool
	// StrictOutput sets strict on the json_schema of Request.Output when
	// non-nil. It is separate from StrictTools: response_format.strict and
	// function.strict are independent on the wire.
	StrictOutput *bool
	// User sets user, the end-user id some servers use for abuse
	// monitoring and caching.
	User string
	// Extra holds top-level body members this package does not model, by
	// name. A member here replaces a modeled one of the same name, "model"
	// and "messages" included.
	Extra map[string]jsontext.Value
}

// API implements fantasy.Option.
func (*Options) API() string { return API }

// invalid reports a fantasy.Request the API cannot express; param names
// the wire member at fault. The server codecs call it too.
func invalid(param, msg string) *fantasy.Error { return wire.Invalid(API, param, msg) }

// options returns defaults with the request's own *Options laid over them
// (wire.Options).
func options(r *fantasy.Request, defaults *Options) *Options {
	return wire.Options(r, defaults, func(own, defaults *Options) {
		// Extra first: it reads which fields the request itself set.
		capped := own.MaxCompletionTokens && r.MaxTokens != 0 // it picks the cap's name
		own.Extra = wire.MergeExtra(own.Extra, defaults.Extra,
			wire.Typed(capped, "max_tokens"),
			wire.Typed(capped, "max_completion_tokens"),
			wire.Typed(own.StrictTools != nil && len(r.Tools) > 0, "tools"),
			wire.Typed(own.StrictOutput != nil && r.Output != nil, "response_format"),
			wire.Typed(own.User != "", "user"))
		own.MaxCompletionTokens = own.MaxCompletionTokens || defaults.MaxCompletionTokens
		own.ReplayReasoning = own.ReplayReasoning || defaults.ReplayReasoning
		own.ReasoningTags = cmp.Or(own.ReasoningTags, defaults.ReasoningTags)
		own.StrictTools = cmp.Or(own.StrictTools, defaults.StrictTools)
		own.StrictOutput = cmp.Or(own.StrictOutput, defaults.StrictOutput)
		own.User = cmp.Or(own.User, defaults.User)
	})
}

// NewRequest converts req to a wire request, with req's own *Options laid
// over opts (which may be nil), as over Client.Options. Messages of the
// zero (unknown) Role and parts of the zero PartKind are skipped: fantasy
// decodes roles and kinds it does not know to zero, and the caller is
// expected to drop them before replay.
func NewRequest(req *fantasy.Request, opts *Options) (*Request, error) {
	return newRequest(req, options(req, opts), nil)
}

// newRequest converts req with opts, already resolved by options.
func newRequest(req *fantasy.Request, opts *Options, hook PartFunc) (*Request, error) {
	if err := wire.CheckReasoning(API, req); err != nil {
		return nil, err
	}
	r := &Request{
		Model:             req.Model,
		Temperature:       req.Temperature,
		TopP:              req.TopP,
		Stop:              Stop(req.Stop),
		ParallelToolCalls: req.ParallelToolCalls,
		User:              opts.User,
		Extra:             maps.Clone(opts.Extra),
	}
	if opts.MaxCompletionTokens {
		r.MaxCompletionTokens = req.MaxTokens
	} else {
		r.MaxTokens = req.MaxTokens
	}
	if req.Reasoning != nil {
		r.ReasoningEffort = effort(req.Reasoning.Effort)
	}
	if o := req.Output; o != nil {
		name := o.Name
		if name == "" {
			name = "response"
		}
		r.ResponseFormat = &ResponseFormat{Type: "json_schema", JSONSchema: &JSONSchema{Name: name, Schema: o.Schema, Strict: opts.StrictOutput}}
	}
	if len(req.Tools) > 0 {
		r.Tools = make([]Tool, len(req.Tools))
		for i, t := range req.Tools {
			r.Tools[i] = Tool{Type: "function", Function: Function{Name: t.Name, Description: t.Description, Parameters: t.Schema, Strict: opts.StrictTools}, Extra: maps.Clone(t.Extra)}
		}
		switch req.ToolChoice.Mode {
		case fantasy.ToolAuto:
			r.ToolChoice.Mode = ToolChoiceAuto
		case fantasy.ToolNone:
			r.ToolChoice.Mode = ToolChoiceNone
		case fantasy.ToolRequired:
			r.ToolChoice.Mode = ToolChoiceRequired
		case fantasy.ToolNamed:
			r.ToolChoice.Function = req.ToolChoice.Name
		}
	}
	system := knownParts(req.System)
	n := len(req.Messages)
	if len(system) > 0 {
		n++
	}
	r.Messages = make([]Message, 0, n)
	c := converter{r: r, opts: opts, model: req.Model, hook: hook}
	if len(system) > 0 {
		content, err := textContent(system, "system")
		if err != nil {
			return nil, err
		}
		m := c.add(Message{Role: RoleSystem, Content: content})
		if hook != nil {
			// system may be req.System's own backing array (knownParts
			// copies only when it drops a part), so the hook gets a copy
			// here too: an edit to p must not reach the caller's history.
			for i := range system {
				extra := &m.Extra
				if m.Content.Parts != nil {
					extra = &m.Content.Parts[i].Extra
				}
				c.hookPart(&system[i], m, extra)
			}
		}
	}
	for i := range req.Messages {
		if err := c.message(&req.Messages[i]); err != nil {
			return nil, err
		}
	}
	c.flushMedia()
	return r, nil
}

func effort(e fantasy.Effort) string { return wire.OpenAIEffort(e) }

// textContent converts parts that may only hold text: a string for one
// part, an array of text parts for several.
func textContent(parts []fantasy.Part, where string) (Content, error) {
	for _, p := range parts {
		if p.Kind != fantasy.PartText {
			return Content{}, invalid("messages", where+" content can only hold text, got "+p.Kind.String())
		}
	}
	if len(parts) == 1 {
		return TextContent(parts[0].Text), nil
	}
	cp := make([]ContentPart, len(parts))
	for i, p := range parts {
		cp[i] = ContentPart{Type: PartText, Text: p.Text}
	}
	return Content{Parts: cp}, nil
}

type converter struct {
	r     *Request
	opts  *Options
	model string // replay reasoning produced for this model
	hook  PartFunc
	// media holds tool-result files; a user message carrying them may only
	// follow the whole run of tool messages.
	media []ContentPart
}

// hookPart passes the hook a copy of p, so an edit to p can neither
// corrupt the caller's history nor silently fail to reach the wire: the
// hook changes the request through m and extra.
//
//go:noinline // inlining the part copy at its seven call sites costs ~0.7 KiB
func (c *converter) hookPart(p *fantasy.Part, m *Message, extra *map[string]jsontext.Value) bool {
	cp := *p
	return c.hook(&cp, m, extra)
}

// add appends m and returns the stored copy.
func (c *converter) add(m Message) *Message {
	c.r.Messages = append(c.r.Messages, m)
	return &c.r.Messages[len(c.r.Messages)-1]
}

func (c *converter) flushMedia() {
	if len(c.media) > 0 {
		c.add(Message{Role: RoleUser, Content: Content{Parts: c.media}})
		c.media = nil
	}
}

// knownParts returns parts without those of the zero PartKind, copying
// only when there are some.
func knownParts(parts []fantasy.Part) []fantasy.Part {
	var out []fantasy.Part
	for i := range parts {
		switch {
		case parts[i].Kind == 0:
			if out == nil {
				out = make([]fantasy.Part, i, len(parts))
				copy(out, parts)
			}
		case out != nil:
			out = append(out, parts[i])
		}
	}
	if out == nil {
		return parts
	}
	return out
}

func (c *converter) message(m *fantasy.Message) error {
	if m.Role == 0 || m.Role > fantasy.RoleTool {
		return nil // unknown: skipped, see NewRequest
	}
	if parts := knownParts(m.Parts); len(parts) != len(m.Parts) {
		m = &fantasy.Message{Role: m.Role, Parts: parts}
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
			if p.Kind != fantasy.PartToolResult || p.ToolResult == nil {
				return invalid("messages", "tool messages can only hold tool results, got "+p.Kind.String())
			}
			if err := c.toolResult(p); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}

// providerExtra turns the raw JSON of a provider part into Extra members,
// dropping the "type" member already modeled as the part's Type. A nil or
// empty Data yields an empty map, which callers may still write deletions
// into.
func providerExtra(p *fantasy.ProviderBlock) map[string]jsontext.Value {
	extra := make(map[string]jsontext.Value)
	var s scanner
	s.reset(p.Data)
	if s.peek() != '{' {
		return extra
	}
	for k := s.first(); k != nil; k = s.next() {
		if string(k) == "type" {
			s.skip()
			continue
		}
		extra[string(k)] = bytes.Clone(s.skip())
	}
	return extra
}

// ownProvider reports whether p is a provider part this API made, the only
// kind it takes back.
//
//go:noinline // not hot; inlined copies cost binary size
func ownProvider(p *fantasy.Part) bool {
	return p.Kind == fantasy.PartProvider && p.Provider != nil && p.Provider.From(API, "")
}

func (c *converter) user(m *fantasy.Message) error {
	simple := len(m.Parts) == 1 && m.Parts[0].Kind == fantasy.PartText
	if simple {
		out := c.add(Message{Role: RoleUser, Content: TextContent(m.Parts[0].Text)})
		if c.hook != nil {
			c.hookPart(&m.Parts[0], out, &out.Extra)
		}
		return nil
	}
	parts := make([]ContentPart, 0, len(m.Parts))
	var from []int // the fantasy part behind each content part
	for i := range m.Parts {
		p := &m.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			parts = append(parts, ContentPart{Type: PartText, Text: p.Text})
			from = append(from, i)
		case fantasy.PartFile:
			fp, err := filePart(p.File)
			if err != nil {
				return err
			}
			parts = append(parts, fp)
			from = append(from, i)
		case fantasy.PartToolResult:
			// Tolerate results filed under the user role.
			if err := c.toolResult(p); err != nil {
				return err
			}
		case fantasy.PartProvider:
			// Unknown parts kept by DecodeRequest (audio, file, unknown
			// types) replay verbatim, but only this API's own: another
			// API's provider block has no OpenAI shape and must not be
			// forwarded as a content part or tool call.
			if ownProvider(p) {
				parts = append(parts, ContentPart{Type: p.Provider.Type, Extra: providerExtra(p.Provider)})
				from = append(from, i)
			}
		default:
			return invalid("messages", "user messages cannot hold "+p.Kind.String()+" parts")
		}
	}
	if len(parts) > 0 {
		c.flushMedia()
		out := c.add(Message{Role: RoleUser, Content: Content{Parts: parts}})
		if c.hook != nil {
			for j, i := range from {
				c.hookPart(&m.Parts[i], out, &out.Content.Parts[j].Extra)
			}
		}
	}
	return nil
}

func (c *converter) assistant(m *fantasy.Message) error {
	out := Message{Role: RoleAssistant}
	var text, reasoning strings.Builder
	var only string // the sole text part, uncopied
	texts := 0
	for i := range m.Parts {
		p := &m.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			if texts == 0 {
				only = p.Text
			} else if texts == 1 {
				text.WriteString(only)
				text.WriteString(p.Text)
			} else {
				text.WriteString(p.Text)
			}
			texts++
		case fantasy.PartReasoning:
			// Below, once the tool calls are known.
		case fantasy.PartToolCall:
			tc := p.ToolCall
			if tc == nil {
				continue
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: tc.ID, Type: "function", Function: FunctionCall{Name: tc.Name, Arguments: wireArguments(tc)}})
		case fantasy.PartProvider:
			// Non-function calls kept by DecodeRequest replay verbatim;
			// the always-emitted empty function member is deleted. Another
			// API's provider block is not ours to replay as a tool call.
			if ownProvider(p) {
				extra := providerExtra(p.Provider)
				extra["function"] = nil
				out.ToolCalls = append(out.ToolCalls, ToolCall{Type: p.Provider.Type, Extra: extra})
			}
		default:
			return invalid("messages", "assistant messages cannot hold "+p.Kind.String()+" parts")
		}
	}
	if texts == 1 {
		out.Content = TextContent(only)
	} else {
		out.Content = TextContent(text.String())
	}
	calls := 0
	for i := range m.Parts {
		p := &m.Parts[i]
		switch {
		case p.Kind == fantasy.PartText && c.hook != nil:
			c.hookPart(p, &out, &out.Extra)
		case p.Kind == fantasy.PartToolCall && p.ToolCall != nil, ownProvider(p):
			// A provider part kept above fills a tool call slot too: not
			// counting it would give the hook the Extra of the call before.
			if c.hook != nil {
				c.hookPart(p, &out, &out.ToolCalls[calls].Extra)
			}
			calls++
		}
	}
	for i := range m.Parts {
		p := &m.Parts[i]
		if p.Kind != fantasy.PartReasoning || c.hook != nil && c.hookPart(p, &out, &out.Extra) {
			continue
		}
		r := p.Reasoning
		if r == nil || r.Text == "" || !(r.From(API, c.model) || c.opts.ReplayReasoning) {
			continue
		}
		if reasoning.Len() > 0 {
			reasoning.WriteByte('\n')
		}
		reasoning.WriteString(r.Text)
	}
	out.ReasoningContent = reasoning.String()
	if out.Content.IsZero() && out.ToolCalls == nil && out.ReasoningContent == "" && len(out.Extra) == 0 {
		return nil // nothing the API would accept
	}
	c.add(out)
	return nil
}

// toolResult adds the tool message for p, a tool result part.
func (c *converter) toolResult(p *fantasy.Part) error {
	tr := p.ToolResult
	if tr == nil {
		return invalid("messages", "tool result part without a result")
	}
	// One text part is the common case; avoid copying large outputs.
	if len(tr.Parts) == 1 && tr.Parts[0].Kind == fantasy.PartText {
		c.addResult(p, Message{Role: RoleTool, ToolCallID: tr.CallID, Content: TextContent(tr.Parts[0].Text)})
		return nil
	}
	var text strings.Builder
	var files int
	for i := range tr.Parts {
		p := &tr.Parts[i]
		switch p.Kind {
		case 0: // unknown: skipped, see NewRequest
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
		default:
			return invalid("messages", "tool results cannot hold "+p.Kind.String()+" parts")
		}
	}
	content := text.String()
	if content == "" && files > 0 {
		content = "The tool returned files; see the following user message."
	}
	c.addResult(p, Message{Role: RoleTool, ToolCallID: tr.CallID, Content: TextContent(content)})
	return nil
}

func (c *converter) addResult(p *fantasy.Part, m Message) {
	out := c.add(m)
	if c.hook != nil {
		c.hookPart(p, out, &out.Extra)
	}
}

// sendable reports whether filePart takes f, an inline file with data and a
// media type, without encoding it.
func sendable(f *fantasy.File) bool {
	switch mt := f.MediaType; mt {
	case "audio/wav", "audio/x-wav", "audio/mpeg", "audio/mp3", "application/pdf":
		return true
	default:
		return f.Name != "" || strings.HasPrefix(mt, "image/") || strings.HasPrefix(mt, "text/")
	}
}

// filePart maps a file: images to image_url, wav/mp3 to input_audio, PDF
// and any other named inline file to file, and text/* inline as text.
func filePart(f *fantasy.File) (ContentPart, error) {
	if f == nil {
		return ContentPart{}, invalid("messages", "file part without a file")
	}
	mt := f.MediaType
	switch {
	case strings.HasPrefix(mt, "image/") || mt == "" && f.URL != "":
		// A URL-only file has no media type on the wire; image_url is the
		// one URL-bearing content part, which is where DecodeRequest files
		// it.
		u := f.URL
		if u == "" {
			u = wire.DataURI(mt, f.Data)
		}
		return ContentPart{Type: PartImageURL, ImageURL: &ImageURL{URL: u, Detail: f.Detail}}, nil
	case mt == "audio/wav" || mt == "audio/x-wav" || mt == "audio/mpeg" || mt == "audio/mp3":
		if f.Data == nil {
			return ContentPart{}, invalid("messages", "audio must be inline data")
		}
		format := "mp3"
		if strings.HasSuffix(mt, "wav") {
			format = "wav"
		}
		return ContentPart{Type: PartInputAudio, InputAudio: &InputAudio{Data: base64.StdEncoding.EncodeToString(f.Data), Format: format}}, nil
	case mt == "application/pdf":
		if f.Data == nil {
			return ContentPart{}, invalid("messages", "PDF must be inline data")
		}
		name := f.Name
		if name == "" {
			name = "document.pdf"
		}
		return ContentPart{Type: PartFile, File: &FileData{FileData: wire.DataURI(mt, f.Data), Filename: name}}, nil
	case strings.HasPrefix(mt, "text/") && f.Data != nil:
		return ContentPart{Type: PartText, Text: string(f.Data)}, nil
	case f.Name != "" && f.Data != nil:
		// Not a type every server takes, but the part that carries it.
		return ContentPart{Type: PartFile, File: &FileData{FileData: wire.DataURI(mt, f.Data), Filename: f.Name}}, nil
	}
	return ContentPart{}, invalid("messages", "unsupported file media type "+mt)
}
