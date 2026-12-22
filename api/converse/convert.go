package converse

import (
	"encoding/json/jsontext"
	"maps"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
)

// defaultMaxTokens is sent with Claude thinking when the request sets no
// cap, since max_tokens must exceed the thinking budget.
const defaultMaxTokens = 4096

// Options are Converse settings. Put one in fantasy.Request.Options, or
// set Client.Options as the defaults it is laid over.
type Options struct {
	// AdditionalModelRequestFields are merged into the request's
	// additionalModelRequestFields, replacing what conversion derived.
	// There is no additionalModelResponseFieldPaths: fantasy events have
	// no slot for the fields it returns.
	// A request's fields merge with the client's, as Extra does.
	AdditionalModelRequestFields map[string]jsontext.Value
	// Extra holds top-level body members this package does not model, by
	// name (guardrailConfig, requestMetadata, ...). A member here replaces
	// a modeled one of the same name.
	Extra map[string]jsontext.Value
}

// API implements fantasy.Option.
func (*Options) API() string { return API }

// Model-dependent fields. Converse documents some request members for a
// few families only, and a model that does not know one answers 400, so
// conversion gates them by the family read from the model id (anthropic.*,
// claude*, amazon.nova-*, mistral.mistral-large-*):
//
//   - toolResult.status "error" is sent for Claude and Nova only; for the
//     rest a failed tool result goes out as a plain result (its text still
//     carries the error).
//   - ToolRequired becomes toolChoice {any:{}} for Claude, Nova and Mistral
//     Large only; elsewhere it is left out, which is auto, because Converse
//     has no other way to force a call and the member would fail the whole
//     request. ToolNamed is sent to every family (see toolConfig).
//   - Claude takes only auto or none tool choice with thinking on, as on
//     Messages; forcing a tool then is an ErrInvalidRequest on "tool_choice".

// family is the model vendor, which decides the model-specific fields.
type family uint8

const (
	familyOther family = iota
	familyAnthropic
	familyNova
	familyNova2
	familyMistral
	familyGPTOSS
)

// familyOf reads the vendor from a model id, inference profile id or ARN
// ("us.anthropic.claude-...", "arn:...:inference-profile/us.amazon.nova-...").
func familyOf(model string) family {
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}
	switch {
	case strings.Contains(model, "anthropic."), strings.Contains(model, "claude"):
		return familyAnthropic
	case strings.Contains(model, "amazon.nova-2"):
		return familyNova2
	case strings.Contains(model, "amazon.nova"):
		return familyNova
	case strings.Contains(model, "mistral."):
		return familyMistral
	case strings.Contains(model, "openai.gpt-oss"):
		return familyGPTOSS
	}
	return familyOther
}

// takesToolStatus reports whether toolResult.status is documented for the
// model: only Claude 3 and 4 and Nova; the others may reject the member.
func (f family) takesToolStatus() bool {
	return f == familyAnthropic || f == familyNova || f == familyNova2
}

// takesAnyToolChoice reports whether toolChoice.any is known to work:
// Claude, Nova and Mistral Large. Other families, Mistral Small and
// Mixtral included, answer 400 to it.
func (f family) takesAnyToolChoice(model string) bool {
	if f == familyAnthropic || f == familyNova || f == familyNova2 {
		return true
	}
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}
	return f == familyMistral && strings.Contains(model, "mistral.mistral-large-")
}

// baseModel strips what varies between ways of naming one model: an ARN's
// prefix and a cross-region inference profile's geography, so switching
// from us. to global. keeps signed reasoning.
func baseModel(id string) string {
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		id = id[i+1:]
	}
	geo, rest, ok := strings.Cut(id, ".")
	if !ok {
		return id
	}
	switch geo {
	case "us", "us-gov", "eu", "apac", "jp", "au", "ca", "global":
		return rest
	}
	return id
}

// effortLevel maps an Effort to the low/medium/high scale Nova 2 and
// gpt-oss take.
func effortLevel(e fantasy.Effort) string {
	switch e {
	case fantasy.EffortMinimal, fantasy.EffortLow:
		return "low"
	case fantasy.EffortHigh, fantasy.EffortXHigh, fantasy.EffortMax:
		return "high"
	}
	return "medium"
}

// options returns defaults with the request's own *Options laid over them
// (wire.Options).
func options(r *fantasy.Request, defaults *Options) *Options {
	return wire.Options(r, defaults, func(own, defaults *Options) {
		// Extra first: it reads which fields the request itself set.
		own.Extra = wire.MergeExtra(own.Extra, defaults.Extra,
			wire.Typed(len(own.AdditionalModelRequestFields) > 0, "additionalModelRequestFields"))
		own.AdditionalModelRequestFields = wire.MergeExtra(own.AdditionalModelRequestFields, defaults.AdditionalModelRequestFields)
	})
}

// NewRequest converts r to a wire request, with r's own *Options laid over
// opts (which may be nil), as over Client.Options. Reasoning is replayed
// only to the model that produced it, and only when signed or redacted,
// since unsigned reasoning is not accepted back. Tool-call IDs the API
// rejects, for their characters or their length, are rewritten, the same way
// in a call and its result. Messages of the zero Role and parts of the zero
// PartKind (names this version could not decode) are skipped.
func NewRequest(r *fantasy.Request, opts *Options) (*Request, error) {
	opts = options(r, opts)
	if err := wire.CheckReasoning(API, r); err != nil {
		return nil, err
	}
	w := &Request{ModelID: r.Model, Extra: maps.Clone(opts.Extra)}
	fam := familyOf(r.Model)
	ic := InferenceConfig{MaxTokens: r.MaxTokens, Temperature: r.Temperature, TopP: r.TopP, StopSequences: r.Stop}
	for i := range r.System {
		p := &r.System[i]
		if p.Kind == 0 {
			continue
		}
		if p.Kind != fantasy.PartText {
			return nil, invalid("system", "system parts must be text, got "+p.Kind.String())
		}
		if p.Text != "" {
			w.System = append(w.System, SystemBlock{Text: p.Text})
		}
		if cp := cachePoint(p.Cache); cp != nil && len(w.System) > 0 {
			w.System = append(w.System, SystemBlock{CachePoint: cp})
		}
	}
	c := converter{model: r.Model, fam: fam, ids: toolIDs{msgs: r.Messages}}
	if err := c.messages(w, r.Messages); err != nil {
		return nil, err
	}
	if err := toolConfig(w, r, &c); err != nil {
		return nil, err
	}
	fields := map[string]jsontext.Value{}
	if err := reasoning(fields, &ic, r, fam); err != nil {
		return nil, err
	}
	if tc := w.ToolConfig; tc != nil && tc.ToolChoice != nil && fam == familyAnthropic && fields["thinking"] != nil && r.Reasoning.Effort != fantasy.EffortNone {
		// Claude allows only auto or none with thinking, as on Messages.
		return nil, invalid("tool_choice", "Claude allows only auto or none tool choice with thinking on (the Messages API rule); turn reasoning off or do not force a tool")
	}
	if r.TopK != nil {
		topK(fields, *r.TopK, fam)
	}
	maps.Copy(fields, opts.AdditionalModelRequestFields)
	if len(fields) > 0 {
		w.AdditionalModelRequestFields = fields
	}
	if ic.MaxTokens != 0 || ic.Temperature != nil || ic.TopP != nil || len(ic.StopSequences) > 0 {
		w.InferenceConfig = &ic
	}
	if o := r.Output; o != nil {
		w.OutputConfig = &OutputConfig{TextFormat: &OutputFormat{
			Type:      "json_schema",
			Structure: OutputStructure{JSONSchema: JSONSchema{Schema: string(o.Schema), Name: o.Name}},
		}}
	}
	return w, nil
}

// reasoning sets the model-specific reasoning fields. Families without a
// documented switch get nothing: DeepSeek R1 and Kimi K2 Thinking reason
// unasked, and the rest do not reason.
//
//	anthropic  thinking {type enabled, budget_tokens}; max_tokens > budget
//	nova-2     reasoningConfig {type enabled, maxReasoningEffort low|medium|high}
//	gpt-oss    reasoning_effort low|medium|high
func reasoning(fields map[string]jsontext.Value, ic *InferenceConfig, r *fantasy.Request, fam family) error {
	rc := r.Reasoning
	if rc == nil {
		return nil
	}
	if rc.Effort == fantasy.EffortNone {
		if fam == familyAnthropic {
			fields["thinking"] = jsontext.Value(`{"type":"disabled"}`)
		}
		return nil
	}
	switch fam {
	case familyAnthropic:
		budget := rc.Budget
		if budget == 0 {
			budget = wire.AnthropicBudget(rc.Effort)
			if r.MaxTokens != 0 && budget >= r.MaxTokens {
				budget = max(r.MaxTokens-1, wire.MinThinkingBudget)
			}
		}
		switch {
		case ic.MaxTokens == 0:
			ic.MaxTokens = budget + defaultMaxTokens
		case budget >= ic.MaxTokens:
			return invalid("maxTokens", "maxTokens must exceed the thinking budget")
		}
		// Claude rejects sampling parameters with thinking on, as on Messages.
		ic.Temperature, ic.TopP = nil, nil
		fields["thinking"] = jsontext.Value(`{"type":"enabled","budget_tokens":` + strconv.Itoa(budget) + `}`)
	case familyNova2:
		fields["reasoningConfig"] = jsontext.Value(`{"type":"enabled","maxReasoningEffort":"` + effortLevel(rc.Effort) + `"}`)
	case familyGPTOSS:
		fields["reasoning_effort"] = jsontext.Value(`"` + effortLevel(rc.Effort) + `"`)
	}
	return nil
}

// topK puts top_k where each family reads it; Nova nests it, and families
// not known to take it drop it rather than fail the request.
func topK(fields map[string]jsontext.Value, k int, fam family) {
	v := jsontext.Value(strconv.Itoa(k))
	switch fam {
	case familyAnthropic, familyMistral:
		fields["top_k"] = v
	case familyNova, familyNova2:
		fields["inferenceConfig"] = jsontext.Value(`{"topK":` + string(v) + `}`)
	}
}

// toolConfig sets tools and tool choice. The API refuses toolUse and
// toolResult blocks without a toolConfig, so a history holding them always
// gets one: the request's tools, or else a stub per tool the history
// names. Converse has no "none" choice and cannot forbid calls: ToolNone
// leaves the tools out when the history allows it and otherwise sends
// them with the default auto choice, so the model may still call one.
func toolConfig(w *Request, r *fantasy.Request, c *converter) error {
	none := r.ToolChoice.Mode == fantasy.ToolNone
	switch {
	case !c.toolBlocks && (len(r.Tools) == 0 || none):
		return nil
	case len(r.Tools) == 0 && len(c.toolNames) == 0:
		return nil // results without names; nothing to declare
	}
	tc := &ToolConfig{}
	if len(r.Tools) == 0 {
		// Converse rejects tool blocks without a toolConfig, so declare the
		// tools the history names.
		for _, n := range c.toolNames {
			tc.Tools = append(tc.Tools, Tool{ToolSpec: &ToolSpec{Name: n, InputSchema: ToolInputSchema{JSON: jsontext.Value(defaultToolSchema)}}})
		}
	}
	// With ToolNone the request's own tools are kept rather than stubs, so
	// a cachePoint over them still matches the cached prefix.
	for i := range r.Tools {
		t := &r.Tools[i]
		tc.Tools = append(tc.Tools, Tool{ToolSpec: &ToolSpec{Name: t.Name, Description: t.Description, InputSchema: ToolInputSchema{JSON: t.Schema}, Extra: maps.Clone(t.Extra)}})
		if cp := cachePoint(t.Cache); cp != nil {
			tc.Tools = append(tc.Tools, Tool{CachePoint: cp})
		}
	}
	switch ch := r.ToolChoice; ch.Mode {
	case fantasy.ToolAuto, fantasy.ToolNone:
		// auto is the default; leaving it out keeps models without
		// toolChoice support working.
	case fantasy.ToolRequired:
		// Families that do not document any behave as auto: sending it
		// would fail the whole request, and Converse offers no other way
		// to force a call there.
		if c.fam.takesAnyToolChoice(c.model) {
			tc.ToolChoice = &ToolChoice{Any: &struct{}{}}
		}
	case fantasy.ToolNamed:
		if ch.Name == "" {
			return invalid("toolChoice", "named tool choice without a name")
		}
		// Sent to every family: the docs limit it to Claude 3 and Nova,
		// but recorded runs show Ministral 3 and DeepSeek V3.2 accept it
		// (testdata/cassettes/v2/converse-*/max_tokens_tool.json).
		tc.ToolChoice = &ToolChoice{Tool: &SpecificTool{Name: ch.Name}}
	default:
		return invalid("toolChoice", "unknown tool choice mode")
	}
	w.ToolConfig = tc
	return nil
}

// cachePoint maps a cache hint; TTLs round up to the API's 5m or 1h
// (wire.CacheTTL). The ttl member is sent whenever the hint sets a TTL,
// whatever the model: the default (no hint TTL) omits it, and a model
// without 1h caching answers with its own error rather than being
// second-guessed here.
func cachePoint(h *fantasy.CacheHint) *CachePoint {
	if h == nil {
		return nil
	}
	return &CachePoint{Type: CachePointDefault, TTL: wire.CacheTTL(h)}
}

type converter struct {
	model      string
	fam        family
	toolBlocks bool     // the history has toolUse or toolResult blocks
	toolNames  []string // distinct tool names in the history, in order
	toolSet    map[string]struct{}
	docs       int
	ids        toolIDs
}

// messages appends msgs to w, merging consecutive messages with the same
// wire role, as Converse requires alternation; tool results are user
// content.
func (c *converter) messages(w *Request, msgs []fantasy.Message) error {
	for i := range msgs {
		m := &msgs[i]
		if m.Role == 0 {
			continue // unknown: never guess it was the user
		}
		role := RoleUser
		if m.Role == fantasy.RoleAssistant {
			role = RoleAssistant
		}
		var blocks []ContentBlock
		n := len(w.Messages)
		if n > 0 && w.Messages[n-1].Role == role {
			blocks = w.Messages[n-1].Content
		}
		before := len(blocks)
		for j := range m.Parts {
			var err error
			if blocks, err = c.part(blocks, &m.Parts[j], m.Role); err != nil {
				return err
			}
		}
		switch {
		case len(blocks) == before:
		case before > 0:
			w.Messages[n-1].Content = blocks
		default:
			w.Messages = append(w.Messages, Message{Role: role, Content: blocks})
		}
	}
	return nil
}

func (c *converter) part(blocks []ContentBlock, p *fantasy.Part, role fantasy.Role) ([]ContentBlock, error) {
	n := len(blocks)
	switch p.Kind {
	case fantasy.PartText:
		if p.Text != "" { // the API rejects blank text blocks
			blocks = append(blocks, ContentBlock{Text: p.Text})
		}
	case fantasy.PartFile:
		if role == fantasy.RoleAssistant {
			return nil, invalid("messages", "assistant messages cannot contain files")
		}
		b, err := c.file(p.File)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, b)
	case fantasy.PartReasoning:
		if role == fantasy.RoleAssistant && p.Reasoning != nil {
			if b, ok := c.reasoning(p.Reasoning); ok {
				blocks = append(blocks, b)
			}
		}
	case fantasy.PartToolCall:
		if tc := p.ToolCall; tc != nil {
			input := tc.Input
			if tc.Invalid || input.Kind() != '{' || !input.IsValid() {
				input = jsontext.Value("{}") // keeps the call paired with its result
			}
			c.tool(tc.Name)
			blocks = append(blocks, ContentBlock{ToolUse: &ToolUseBlock{ToolUseID: c.ids.id(tc.ID), Name: tc.Name, Input: input}})
		}
	case fantasy.PartToolResult:
		if res := p.ToolResult; res != nil {
			b, err := c.toolResult(res)
			if err != nil {
				return nil, err
			}
			c.tool(res.Name)
			blocks = append(blocks, b)
		}
	case fantasy.PartProvider:
		// Converse has no provider-executed blocks to replay.
	case 0: // unknown kind
	default:
		return nil, invalid("messages", "unsupported part kind "+p.Kind.String())
	}
	if cp := cachePoint(p.Cache); cp != nil && len(blocks) > n {
		blocks = append(blocks, ContentBlock{CachePoint: cp})
	}
	return blocks, nil
}

// tool notes a tool block in the history and the tool it names.
func (c *converter) tool(name string) {
	c.toolBlocks = true
	if name == "" {
		return
	}
	// A set, not a slice scan: a history that names a tool in every turn
	// must not cost the square of the turns.
	if c.toolSet == nil {
		c.toolSet = make(map[string]struct{}, 8)
	}
	if _, seen := c.toolSet[name]; !seen {
		c.toolSet[name] = struct{}{}
		c.toolNames = append(c.toolNames, name)
	}
}

func (c *converter) reasoning(r *fantasy.Reasoning) (ContentBlock, bool) {
	p, _, _ := strings.Cut(r.Producer, "#")
	if !r.From(API, "") || baseModel(p[len(API)+1:]) != baseModel(c.model) {
		return ContentBlock{}, false
	}
	switch {
	case len(r.Encrypted) > 0:
		return ContentBlock{ReasoningContent: &ReasoningContentBlock{RedactedContent: r.Encrypted}}, true
	case len(r.Signature) > 0:
		return ContentBlock{ReasoningContent: &ReasoningContentBlock{ReasoningText: &ReasoningText{Text: r.Text, Signature: string(r.Signature)}}}, true
	}
	return ContentBlock{}, false
}

func (c *converter) toolResult(res *fantasy.ToolResult) (ContentBlock, error) {
	tr := &ToolResultBlock{ToolUseID: c.ids.id(res.CallID), Content: []ToolResultContent{}}
	if res.IsError && c.fam.takesToolStatus() {
		tr.Status = ToolResultError
	}
	for i := range res.Parts {
		p := &res.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			if p.Text != "" {
				tr.Content = append(tr.Content, ToolResultContent{Text: p.Text})
			}
		case fantasy.PartFile:
			b, err := c.file(p.File)
			if err != nil {
				return ContentBlock{}, err
			}
			tr.Content = append(tr.Content, ToolResultContent{Image: b.Image, Document: b.Document})
		case 0: // unknown kind
		default:
			return ContentBlock{}, invalid("messages", "tool results hold text and files, got "+p.Kind.String())
		}
	}
	if len(tr.Content) == 0 {
		// Blank text is rejected, and so is an empty list on some models.
		tr.Content = append(tr.Content, ToolResultContent{Text: "(no output)"})
	}
	return ContentBlock{ToolResult: tr}, nil
}

// imageFormat and documentFormat map media types to Converse formats.
// Switches, not maps: a package-level map is built at startup.
func imageFormat(mt string) string {
	switch mt {
	case "image/png":
		return "png"
	case "image/jpeg", "image/jpg":
		return "jpeg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	}
	return ""
}

func documentFormat(mt string) string {
	switch mt {
	case "application/pdf":
		return "pdf"
	case "text/csv":
		return "csv"
	case "text/plain":
		return "txt"
	case "text/markdown":
		return "md"
	case "text/html":
		return "html"
	case "application/msword":
		return "doc"
	case "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		return "docx"
	case "application/vnd.ms-excel":
		return "xls"
	case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return "xlsx"
	}
	return ""
}

func (c *converter) file(f *fantasy.File) (ContentBlock, error) {
	if f == nil {
		return ContentBlock{}, invalid("messages", "file part without a file")
	}
	mt, _, _ := strings.Cut(f.MediaType, ";")
	mt = strings.ToLower(strings.TrimSpace(mt))
	var loc *S3Location
	if f.URL != "" {
		if !strings.HasPrefix(f.URL, "s3://") {
			return ContentBlock{}, invalid("messages", "Converse reads files inline or from s3:// URLs, got "+f.URL)
		}
		loc = &S3Location{URI: f.URL}
	}
	if format := imageFormat(mt); format != "" {
		return ContentBlock{Image: &ImageBlock{Format: format, Source: ImageSource{Bytes: f.Data, S3Location: loc}}}, nil
	}
	if format := documentFormat(mt); format != "" {
		c.docs++
		return ContentBlock{Document: &DocumentBlock{Format: format, Name: documentName(f.Name, c.docs), Source: DocumentSource{Bytes: f.Data, S3Location: loc}}}, nil
	}
	return ContentBlock{}, invalid("messages", "unsupported media type "+f.MediaType)
}

// documentName fits name to the API's rules (alphanumerics, single
// spaces, hyphens, parentheses, square brackets), numbering unnamed
// documents so names stay unique.
func documentName(name string, n int) string {
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	var b strings.Builder
	space := false
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '(', r == ')', r == '[', r == ']':
			b.WriteRune(r)
			space = false
		case !space && b.Len() > 0:
			b.WriteByte(' ')
			space = true
		}
	}
	if s := strings.TrimSpace(b.String()); s != "" {
		return s
	}
	return "document-" + strconv.Itoa(n)
}

// invalid reports a request the API cannot express; the server codecs
// call it too.
func invalid(param, msg string) *fantasy.Error { return wire.Invalid(API, param, msg) }
