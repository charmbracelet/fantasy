package chatcompletions

import (
	"encoding/base64"
	"maps"
	"strings"

	"charm.land/fantasy/v2"
)

// Options are chat-completions request settings. Put one in
// fantasy.Request.Options, or set Client.Options as the default.
type Options struct {
	// MaxCompletionTokens sends MaxTokens as max_completion_tokens, which
	// OpenAI reasoning models require, instead of max_tokens.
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
	// ParallelToolCalls sets parallel_tool_calls when non-nil.
	ParallelToolCalls *bool
	// StrictTools sets function.strict on every tool when non-nil.
	StrictTools *bool
	// User sets the end-user id.
	User string
}

// API implements fantasy.Option.
func (*Options) API() string { return API }

// convertError reports a fantasy.Request the API cannot express.
func convertError(msg string) error {
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: msg}
}

// NewRequest converts req to a wire request. opts may be nil.
func NewRequest(req *fantasy.Request, opts *Options) (*Request, error) {
	if opts == nil {
		opts = &Options{}
	}
	r := &Request{
		Model:             req.Model,
		Temperature:       req.Temperature,
		TopP:              req.TopP,
		Stop:              Stop(req.Stop),
		ParallelToolCalls: opts.ParallelToolCalls,
		User:              opts.User,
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
		r.ResponseFormat = &ResponseFormat{Type: "json_schema", JSONSchema: &JSONSchema{Name: name, Schema: o.Schema, Strict: opts.StrictTools}}
	}
	if len(req.Tools) > 0 {
		r.Tools = make([]Tool, len(req.Tools))
		for i, t := range req.Tools {
			r.Tools[i] = Tool{Type: "function", Function: Function{Name: t.Name, Description: t.Description, Parameters: t.Schema, Strict: opts.StrictTools}}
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
	if len(req.Extra) > 0 {
		r.Extra = maps.Clone(req.Extra)
	}
	n := len(req.Messages)
	if len(req.System) > 0 {
		n++
	}
	r.Messages = make([]Message, 0, n)
	if len(req.System) > 0 {
		c, err := textContent(req.System, "system")
		if err != nil {
			return nil, err
		}
		r.Messages = append(r.Messages, Message{Role: RoleSystem, Content: c})
	}
	c := converter{r: r, opts: opts, model: req.Model}
	for i := range req.Messages {
		if err := c.message(&req.Messages[i]); err != nil {
			return nil, err
		}
	}
	c.flushMedia()
	return r, nil
}

func effort(e fantasy.Effort) string {
	switch e {
	case fantasy.EffortNone:
		return "none"
	case fantasy.EffortMinimal:
		return "minimal"
	case fantasy.EffortLow:
		return "low"
	case fantasy.EffortMedium:
		return "medium"
	case fantasy.EffortHigh:
		return "high"
	case fantasy.EffortMax:
		return "xhigh"
	}
	return ""
}

// textContent converts parts that may only hold text: a string for one
// part, an array of text parts for several.
func textContent(parts []fantasy.Part, where string) (Content, error) {
	for _, p := range parts {
		if p.Kind != fantasy.PartText {
			return Content{}, convertError(where + " content can only hold text, got " + p.Kind.String())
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
	// media holds tool-result files; a user message carrying them may only
	// follow the whole run of tool messages.
	media []ContentPart
}

func (c *converter) add(m Message) { c.r.Messages = append(c.r.Messages, m) }

func (c *converter) flushMedia() {
	if len(c.media) > 0 {
		c.add(Message{Role: RoleUser, Content: Content{Parts: c.media}})
		c.media = nil
	}
}

func (c *converter) message(m *fantasy.Message) error {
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
				return convertError("tool messages can only hold tool results, got " + p.Kind.String())
			}
			if err := c.toolResult(p.ToolResult); err != nil {
				return err
			}
		}
		return nil
	}
	return convertError("unknown role " + m.Role.String())
}

func (c *converter) user(m *fantasy.Message) error {
	simple := len(m.Parts) == 1 && m.Parts[0].Kind == fantasy.PartText
	if simple {
		c.add(Message{Role: RoleUser, Content: TextContent(m.Parts[0].Text)})
		return nil
	}
	parts := make([]ContentPart, 0, len(m.Parts))
	for i := range m.Parts {
		p := &m.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			parts = append(parts, ContentPart{Type: PartText, Text: p.Text})
		case fantasy.PartFile:
			fp, err := filePart(p.File)
			if err != nil {
				return err
			}
			parts = append(parts, fp)
		case fantasy.PartToolResult:
			// Tolerate results filed under the user role.
			if err := c.toolResult(p.ToolResult); err != nil {
				return err
			}
		default:
			return convertError("user messages cannot hold " + p.Kind.String() + " parts")
		}
	}
	if len(parts) > 0 {
		c.flushMedia()
		c.add(Message{Role: RoleUser, Content: Content{Parts: parts}})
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
			if texts++; texts == 1 {
				only = p.Text
			}
			text.WriteString(p.Text)
		case fantasy.PartReasoning:
			r := p.Reasoning
			if r == nil || r.Text == "" || !(r.From(API, c.model) || c.opts.ReplayReasoning) {
				continue
			}
			if reasoning.Len() > 0 {
				reasoning.WriteByte('\n')
			}
			reasoning.WriteString(r.Text)
		case fantasy.PartToolCall:
			tc := p.ToolCall
			if tc == nil || tc.Provider {
				continue // server-side tools have nothing to replay here
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: tc.ID, Type: "function", Function: FunctionCall{Name: tc.Name, Arguments: wireArguments(tc)}})
		default:
			return convertError("assistant messages cannot hold " + p.Kind.String() + " parts")
		}
	}
	if texts == 1 {
		out.Content = TextContent(only)
	} else {
		out.Content = TextContent(text.String())
	}
	out.ReasoningContent = reasoning.String()
	if out.Content.IsZero() && out.ToolCalls == nil && out.ReasoningContent == "" {
		return nil // nothing the API would accept
	}
	c.add(out)
	return nil
}

func (c *converter) toolResult(tr *fantasy.ToolResult) error {
	// One text part is the common case; avoid copying large outputs.
	if len(tr.Parts) == 1 && tr.Parts[0].Kind == fantasy.PartText {
		c.add(Message{Role: RoleTool, ToolCallID: tr.CallID, Content: TextContent(tr.Parts[0].Text)})
		return nil
	}
	var text strings.Builder
	var files int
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
		default:
			return convertError("tool results cannot hold " + p.Kind.String() + " parts")
		}
	}
	content := text.String()
	if content == "" && files > 0 {
		content = "The tool returned files; see the following user message."
	}
	c.add(Message{Role: RoleTool, ToolCallID: tr.CallID, Content: TextContent(content)})
	return nil
}

// filePart maps a file: images to image_url, wav/mp3 to input_audio, PDF
// to file, and text/* inline as text.
func filePart(f *fantasy.File) (ContentPart, error) {
	if f == nil {
		return ContentPart{}, convertError("file part without a file")
	}
	mt := f.MediaType
	switch {
	case strings.HasPrefix(mt, "image/"):
		u := f.URL
		if u == "" {
			u = dataURI(mt, f.Data)
		}
		return ContentPart{Type: PartImageURL, ImageURL: &ImageURL{URL: u}}, nil
	case mt == "audio/wav" || mt == "audio/x-wav" || mt == "audio/mpeg" || mt == "audio/mp3":
		if f.Data == nil {
			return ContentPart{}, convertError("audio must be inline data")
		}
		format := "mp3"
		if strings.HasSuffix(mt, "wav") {
			format = "wav"
		}
		return ContentPart{Type: PartInputAudio, InputAudio: &InputAudio{Data: base64.StdEncoding.EncodeToString(f.Data), Format: format}}, nil
	case mt == "application/pdf":
		if f.Data == nil {
			return ContentPart{}, convertError("PDF must be inline data")
		}
		name := f.Name
		if name == "" {
			name = "document.pdf"
		}
		return ContentPart{Type: PartFile, File: &FileData{FileData: dataURI(mt, f.Data), Filename: name}}, nil
	case strings.HasPrefix(mt, "text/") && f.Data != nil:
		return ContentPart{Type: PartText, Text: string(f.Data)}, nil
	}
	return ContentPart{}, convertError("unsupported file media type " + mt)
}

func dataURI(mt string, data []byte) string {
	prefix := "data:" + mt + ";base64,"
	b := make([]byte, len(prefix)+base64.StdEncoding.EncodedLen(len(data)))
	copy(b, prefix)
	base64.StdEncoding.Encode(b[len(prefix):], data)
	return string(b)
}
