package generatecontent

import (
	"cmp"
	"encoding/json/jsontext"
	"maps"
	"slices"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
)

// Options are generateContent settings. Put one in fantasy.Request.Options,
// or set Client.Options as the defaults it is laid over.
type Options struct {
	// ThinkingLevel (MINIMAL, LOW, MEDIUM, HIGH) replaces the level
	// Request.Reasoning derives; at most one of it and ThinkingBudget may
	// be set.
	ThinkingLevel string
	// ThinkingBudget replaces the token budget Request.Reasoning derives;
	// -1 asks for a dynamic budget and 0 turns thinking off where the
	// model allows it.
	ThinkingBudget *int
	// HideThoughts leaves includeThoughts off when reasoning is requested:
	// signatures still come back, summaries do not.
	HideThoughts bool
	// CachedContent names a cache made with the cachedContents API
	// ("cachedContents/abc"; the Vertex adapter expands it under the
	// project).
	CachedContent string
	// Tools are sent verbatim after the function declarations: built-in
	// tools such as {"googleSearch":{}} or {"codeExecution":{}}.
	Tools []Tool
	// Extra holds top-level body members this package does not model, by
	// name. A member here replaces a modeled one of the same name, "contents"
	// included.
	Extra map[string]jsontext.Value
}

// API implements fantasy.Option.
func (*Options) API() string { return API }

// options returns defaults with the request's own *Options laid over them
// (wire.Options). ThinkingLevel and ThinkingBudget are one setting, since
// the API refuses both: a request that gives either replaces both.
func options(r *fantasy.Request, defaults *Options) *Options {
	return wire.Options(r, defaults, func(own, defaults *Options) {
		// Extra first: it reads which fields the request itself set.
		own.Extra = wire.MergeExtra(own.Extra, defaults.Extra,
			wire.Typed(own.ThinkingLevel != "" || own.ThinkingBudget != nil || own.HideThoughts && r.Reasoning != nil, "generationConfig"),
			wire.Typed(own.CachedContent != "", "cachedContent"),
			wire.Typed(own.Tools != nil, "tools"))
		if own.ThinkingLevel == "" && own.ThinkingBudget == nil {
			own.ThinkingLevel, own.ThinkingBudget = defaults.ThinkingLevel, defaults.ThinkingBudget
		}
		own.HideThoughts = own.HideThoughts || defaults.HideThoughts
		own.CachedContent = cmp.Or(own.CachedContent, defaults.CachedContent)
		if own.Tools == nil {
			own.Tools = defaults.Tools
		}
	})
}

// NewRequest converts r to a wire request, with r's own *Options laid over
// opts (which may be nil), as over Client.Options. Messages of the zero
// Role and parts of the zero PartKind (names this version could not decode)
// are skipped.
func NewRequest(r *fantasy.Request, opts *Options) (*Request, error) {
	opts = options(r, opts)
	if err := wire.CheckReasoning(API, r); err != nil {
		return nil, err
	}
	w := &Request{Model: r.Model, CachedContent: opts.CachedContent, Extra: maps.Clone(opts.Extra)}
	for i := range r.System {
		p := &r.System[i]
		if p.Kind == 0 {
			continue
		}
		if p.Kind != fantasy.PartText {
			return nil, invalid("systemInstruction", "system parts must be text, got "+p.Kind.String())
		}
		if p.Text != "" {
			if w.SystemInstruction == nil {
				w.SystemInstruction = &Content{}
			}
			w.SystemInstruction.Parts = append(w.SystemInstruction.Parts, Part{Text: p.Text})
		}
	}
	c := converter{signs: generation(r.Model) >= 3}
	if err := c.messages(w, r.Messages); err != nil {
		return nil, err
	}
	if len(r.Tools) > 0 {
		decls := make([]FunctionDeclaration, len(r.Tools))
		for i, t := range r.Tools {
			decls[i] = FunctionDeclaration{Name: t.Name, Description: t.Description, ParametersJSONSchema: sanitize(t.Schema), Extra: maps.Clone(t.Extra)}
			if len(t.Schema) == 0 {
				decls[i].ParametersJSONSchema = jsontext.Value(`{"type":"object"}`)
			}
		}
		w.Tools = append(w.Tools, Tool{FunctionDeclarations: decls})
	}
	w.Tools = append(w.Tools, opts.Tools...)
	if err := toolConfig(w, r.ToolChoice); err != nil {
		return nil, err
	}
	g := GenerationConfig{
		MaxOutputTokens: r.MaxTokens,
		Temperature:     r.Temperature,
		TopP:            r.TopP,
		TopK:            r.TopK,
		StopSequences:   r.Stop,
	}
	if o := r.Output; o != nil {
		g.ResponseMimeType = "application/json"
		g.ResponseJSONSchema = sanitize(o.Schema)
	}
	if err := thinking(&g, r, opts); err != nil {
		return nil, err
	}
	if g.MaxOutputTokens != 0 || g.Temperature != nil || g.TopP != nil || g.TopK != nil ||
		len(g.StopSequences) > 0 || g.ResponseMimeType != "" || g.ThinkingConfig != nil {
		w.GenerationConfig = &g
	}
	return w, nil
}

func toolConfig(w *Request, c fantasy.ToolChoice) error {
	var f FunctionCallingConfig
	switch c.Mode {
	case fantasy.ToolAuto:
		return nil // AUTO is the default
	case fantasy.ToolNone:
		f.Mode = ModeNone
	case fantasy.ToolRequired:
		f.Mode = ModeAny
	case fantasy.ToolNamed:
		if c.Name == "" {
			return invalid("toolConfig", "named tool choice without a name")
		}
		f.Mode, f.AllowedFunctionNames = ModeAny, []string{c.Name}
	default:
		return invalid("toolConfig", "unknown tool choice mode")
	}
	w.ToolConfig = &ToolConfig{FunctionCallingConfig: &f}
	return nil
}

type converter struct {
	names map[string]string // call ID to tool name, for results without one
	signs bool              // the model validates function call signatures (Gemini 3+)
}

// messages appends msgs to w. Consecutive messages with the same wire
// role are merged; tool results are user content. Every call is replayed
// with its ID, so results pair by ID on models that set them and by
// order on those that do not.
func (c *converter) messages(w *Request, msgs []fantasy.Message) error {
	turn := currentTurn(msgs)
	for i := range msgs {
		m := &msgs[i]
		if m.Role == 0 {
			continue // unknown: never guess it was the user
		}
		role := RoleUser
		if m.Role == fantasy.RoleAssistant {
			role = RoleModel
		}
		var parts []Part
		n := len(w.Contents)
		if n > 0 && w.Contents[n-1].Role == role {
			parts = w.Contents[n-1].Parts
		}
		before := len(parts)
		var err error
		switch m.Role {
		case fantasy.RoleAssistant:
			parts, err = c.model(parts, m.Parts, i >= turn)
		default:
			parts, err = c.user(parts, m.Parts)
		}
		if err != nil {
			return err
		}
		switch {
		case len(parts) == before:
		case before > 0:
			w.Contents[n-1].Parts = parts
		default:
			w.Contents = append(w.Contents, Content{Role: role, Parts: parts})
		}
	}
	return nil
}

// currentTurn returns the index of the last user message holding more
// than tool results: Gemini 3 validates signatures from there on.
func currentTurn(msgs []fantasy.Message) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == fantasy.RoleUser {
			return i
		}
	}
	return 0
}

// model converts an assistant message. A signature-only reasoning part
// is put back on the part after it, or on an empty text part when nothing
// follows; thoughts return as thought parts. When a current-turn step
// holds no Gemini signature at all, its first function call gets
// SkipSignature, since Gemini 3 rejects the step otherwise.
func (c *converter) model(out []Part, in []fantasy.Part, current bool) ([]Part, error) {
	var sig []byte
	// signed means the step's calls need no placeholder: the first call is
	// handled, or the model signed one of them itself.
	signed := slices.ContainsFunc(in, func(p fantasy.Part) bool {
		return p.Kind == fantasy.PartReasoning && p.Reasoning != nil && len(p.Reasoning.Signature) > 0 && p.Reasoning.From(API, "")
	})
	attach := func(p Part) {
		if sig != nil {
			p.ThoughtSignature, sig = sig, nil
		}
		out = append(out, p)
	}
	for i := range in {
		p := &in[i]
		switch p.Kind {
		case fantasy.PartReasoning:
			r := p.Reasoning
			if r == nil || !r.From(API, "") {
				continue // the API keeps compatible thoughts and drops the rest
			}
			if sig != nil {
				attach(Part{}) // two signatures in a row: keep the first on its own part
			}
			switch {
			case r.Text != "":
				attach(Part{Text: r.Text, Thought: true, ThoughtSignature: r.Signature})
			case len(r.Signature) > 0:
				sig = r.Signature
			}
		case fantasy.PartText:
			if p.Text != "" || sig != nil {
				attach(Part{Text: p.Text})
			}
		case fantasy.PartFile:
			fp, err := filePart(p.File)
			if err != nil {
				return nil, err
			}
			attach(fp)
		case fantasy.PartToolCall:
			tc := p.ToolCall
			if tc == nil {
				continue
			}
			args := tc.Input
			if tc.Invalid || args.Kind() != '{' || !args.IsValid() {
				args = jsontext.Value("{}") // args must be an object; the call was never run
			}
			if c.names == nil {
				c.names = map[string]string{}
			}
			c.names[tc.ID] = tc.Name
			fp := Part{FunctionCall: &FunctionCall{ID: tc.ID, Name: tc.Name, Args: args}}
			if !signed && sig == nil && current && c.signs {
				fp.ThoughtSignature = skipSignatureBytes()
			}
			signed = true
			attach(fp)
		case fantasy.PartProvider:
			pv := p.Provider
			if pv == nil || !pv.From(API, "") || pv.Data.Kind() != '{' || !pv.Data.IsValid() {
				continue
			}
			if sig != nil {
				attach(Part{}) // Raw is written verbatim, so the signature gets its own part
			}
			out = append(out, Part{Raw: pv.Data})
		case fantasy.PartToolResult:
			return nil, invalid("contents", "assistant messages cannot hold tool results")
		case 0: // unknown kind
		default:
			return nil, invalid("contents", "unsupported part kind "+p.Kind.String())
		}
	}
	if sig != nil {
		attach(Part{})
	}
	return out, nil
}

// user converts a user or tool message. Media in tool results follows
// all of the message's function responses as sibling parts: models before
// Gemini 3 reject media nested in a functionResponse.
func (c *converter) user(out []Part, in []fantasy.Part) ([]Part, error) {
	var media []Part
	for i := range in {
		p := &in[i]
		switch p.Kind {
		case fantasy.PartText:
			if p.Text != "" {
				out = append(out, Part{Text: p.Text})
			}
		case fantasy.PartFile:
			fp, err := filePart(p.File)
			if err != nil {
				return nil, err
			}
			out = append(out, fp)
		case fantasy.PartToolResult:
			res := p.ToolResult
			if res == nil {
				continue
			}
			fr, m, err := c.functionResponse(res)
			if err != nil {
				return nil, err
			}
			out = append(out, Part{FunctionResponse: fr})
			media = append(media, m...)
		case fantasy.PartReasoning, fantasy.PartProvider, 0:
		default:
			return nil, invalid("contents", "unsupported part kind "+p.Kind.String())
		}
	}
	return append(out, media...), nil
}

// functionResponse answers with {"output": text} or {"error": text}, the
// keys the API documents; several text parts are joined by newlines.
func (c *converter) functionResponse(res *fantasy.ToolResult) (*FunctionResponse, []Part, error) {
	var text string
	var media []Part
	for i := range res.Parts {
		p := &res.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			switch {
			case text == "":
				text = p.Text // usually the only one: no copy
			case p.Text != "":
				text += "\n" + p.Text
			}
		case fantasy.PartFile:
			fp, err := filePart(p.File)
			if err != nil {
				return nil, nil, err
			}
			media = append(media, fp)
		case 0: // unknown kind
		default:
			return nil, nil, invalid("contents", "tool results hold text and files, got "+p.Kind.String())
		}
	}
	name := res.Name
	if name == "" {
		name = c.names[res.CallID]
	}
	return &FunctionResponse{ID: res.CallID, Name: name, text: text, isErr: res.IsError}, media, nil
}

func filePart(f *fantasy.File) (Part, error) {
	if f == nil {
		return Part{}, invalid("contents", "file part without a file")
	}
	if f.MediaType == "" {
		return Part{}, invalid("contents", "file part without a media type")
	}
	if f.URL != "" {
		return Part{FileData: &FileData{MimeType: f.MediaType, FileURI: f.URL}}, nil
	}
	return Part{InlineData: &Blob{MimeType: f.MediaType, Data: f.Data}}, nil
}

// invalid reports a request the API cannot express; the server codecs
// call it too.
func invalid(param, msg string) *fantasy.Error { return wire.Invalid(API, param, msg) }
