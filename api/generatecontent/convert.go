package generatecontent

import (
	"encoding/json/jsontext"
	"maps"
	"strings"

	"charm.land/fantasy/v2"
)

// Options are generateContent settings for a fantasy.Request.
type Options struct {
	// ThinkingLevel (MINIMAL, LOW, MEDIUM, HIGH) and ThinkingBudget
	// replace what Request.Reasoning derives; at most one may be set.
	ThinkingLevel  string
	ThinkingBudget *int
	// HideThoughts leaves includeThoughts off when reasoning is requested:
	// signatures still come back, summaries do not.
	HideThoughts bool
	// CachedContent names a cache made with the cachedContents API
	// ("cachedContents/abc").
	CachedContent string
	// Tools are sent verbatim after the function declarations: built-in
	// tools such as {"googleSearch":{}} or {"codeExecution":{}}.
	Tools []Tool
}

func (*Options) API() string { return API }

// legacyThinking reports whether model takes a token budget rather than a
// thinking level (Gemini 2.5 and earlier, Gemma).
func legacyThinking(model string) bool {
	m := model[strings.LastIndexByte(model, '/')+1:]
	return strings.HasPrefix(m, "gemini-1") || strings.HasPrefix(m, "gemini-2") || strings.HasPrefix(m, "gemma")
}

// effortBudget maps an Effort to a Gemini 2.5 thinking budget; -1 asks for
// dynamic thinking.
func effortBudget(e fantasy.Effort) int {
	switch e {
	case fantasy.EffortNone:
		return 0
	case fantasy.EffortMinimal:
		return 512
	case fantasy.EffortLow:
		return 2048
	case fantasy.EffortMedium:
		return 8192
	case fantasy.EffortHigh:
		return 16384
	case fantasy.EffortMax:
		return 32768
	}
	return -1
}

// effortLevel maps an Effort to a Gemini 3 thinking level; Gemini 3
// cannot turn thinking off, so None is MINIMAL.
func effortLevel(e fantasy.Effort) string {
	switch e {
	case fantasy.EffortNone, fantasy.EffortMinimal:
		return "MINIMAL"
	case fantasy.EffortLow:
		return "LOW"
	case fantasy.EffortMedium:
		return "MEDIUM"
	case fantasy.EffortHigh, fantasy.EffortMax:
		return "HIGH"
	}
	return "" // the model default
}

// NewRequest converts r to a wire request.
func NewRequest(r *fantasy.Request) (*Request, error) {
	opts, _ := fantasy.OptionFor[*Options](r)
	if opts == nil {
		opts = &Options{}
	}
	w := &Request{Model: r.Model, CachedContent: opts.CachedContent, Extra: maps.Clone(r.Extra)}
	for i := range r.System {
		p := &r.System[i]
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
	c := converter{signs: !legacyThinking(r.Model)}
	if err := c.messages(w, r.Messages); err != nil {
		return nil, err
	}
	if len(r.Tools) > 0 {
		decls := make([]FunctionDeclaration, len(r.Tools))
		for i, t := range r.Tools {
			decls[i] = FunctionDeclaration{Name: t.Name, Description: t.Description, ParametersJSONSchema: sanitize(t.Schema)}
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

// thinking sets thinkingConfig. Without Request.Reasoning the model's
// default applies; with it, thought summaries are requested and the
// budget or level comes from Budget, Effort or the options.
func thinking(g *GenerationConfig, r *fantasy.Request, opts *Options) error {
	if opts.ThinkingLevel != "" && opts.ThinkingBudget != nil {
		return invalid("thinkingConfig", "thinking level and budget are mutually exclusive")
	}
	rc := r.Reasoning
	if rc == nil && opts.ThinkingLevel == "" && opts.ThinkingBudget == nil {
		return nil
	}
	t := &ThinkingConfig{ThinkingLevel: opts.ThinkingLevel, ThinkingBudget: opts.ThinkingBudget}
	legacy := legacyThinking(r.Model)
	switch {
	case t.ThinkingLevel != "" || t.ThinkingBudget != nil:
	case !legacy && rc.Effort != fantasy.EffortDefault:
		t.ThinkingLevel = effortLevel(rc.Effort) // the recommended control from Gemini 3 on
	case rc.Budget > 0:
		b := rc.Budget
		t.ThinkingBudget = &b
	case legacy:
		b := effortBudget(rc.Effort)
		t.ThinkingBudget = &b
	default:
		t.ThinkingLevel = effortLevel(rc.Effort)
	}
	off := t.ThinkingBudget != nil && *t.ThinkingBudget == 0 || rc != nil && rc.Effort == fantasy.EffortNone
	t.IncludeThoughts = rc != nil && !off && !opts.HideThoughts
	g.ThinkingConfig = t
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
// follows; thoughts return as thought parts. The first function call of a
// current-turn step without a Gemini signature gets SkipSignature, since
// Gemini 3 rejects the step otherwise.
func (c *converter) model(out []Part, in []fantasy.Part, current bool) ([]Part, error) {
	var sig []byte
	signed := false // the step's first function call is handled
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
				fp.ThoughtSignature = SkipSignatureBytes()
			}
			signed = true
			attach(fp)
		case fantasy.PartProvider:
			pv := p.Provider
			if pv == nil || !pv.From(API, "") || pv.Data.Kind() != '{' || !pv.Data.IsValid() {
				continue
			}
			attach(Part{Raw: pv.Data})
		case fantasy.PartToolResult:
			return nil, invalid("contents", "assistant messages cannot hold tool results")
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
		case fantasy.PartReasoning, fantasy.PartProvider:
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

func invalid(param, msg string) *fantasy.Error {
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Param: param, Message: msg}
}
