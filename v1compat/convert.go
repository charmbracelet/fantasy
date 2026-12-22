package v1compat

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	"regexp"
	"strconv"
	"strings"
	"time"

	v1 "charm.land/fantasy"
	v2 "charm.land/fantasy/v2"
	"github.com/google/uuid"
)

// conv holds what converting one v1 Call needs to remember.
type conv struct {
	model string
	// names maps the id of every tool call in the conversation to its tool,
	// which v1 tool results do not carry.
	names map[string]string
	// used is the set of those ids: a new call must not reuse one.
	used map[string]struct{}
	// typed lists the reasoning made from v1 metadata, whose Producer
	// follows Request.Model if WithPrepare changes it.
	typed []*v2.Reasoning
}

// newConv prepares the conversion of a call for model.
func newConv(model string) *conv {
	return &conv{model: model, names: map[string]string{}, used: map[string]struct{}{}}
}

// call records a tool call the conversation holds: its id is taken, so a
// new call cannot reuse it, and its tool answers its results.
func (c *conv) call(id, name string) {
	c.names[id] = name
	c.used[id] = struct{}{}
}

// request converts a v1 Call. The warnings name what v2 cannot carry, and
// used is the set of call ids the conversation already holds.
func (l *lm) request(call v1.Call) (*v2.Request, []v1.CallWarning, map[string]struct{}, error) {
	r := &v2.Request{Model: l.model, Temperature: call.Temperature, TopP: call.TopP, Header: l.header.Clone()}
	if call.MaxOutputTokens != nil {
		r.MaxTokens = int(*call.MaxOutputTokens)
	}
	if call.TopK != nil {
		k := int(*call.TopK)
		r.TopK = &k
	}
	var warns []v1.CallWarning
	if call.PresencePenalty != nil {
		warns = append(warns, v1.CallWarning{Type: v1.CallWarningTypeUnsupportedSetting, Setting: "PresencePenalty", Details: "fantasy v2 has no such setting"})
	}
	if call.FrequencyPenalty != nil {
		warns = append(warns, v1.CallWarning{Type: v1.CallWarningTypeUnsupportedSetting, Setting: "FrequencyPenalty", Details: "fantasy v2 has no such setting"})
	}
	if call.UserAgent != "" {
		r.Header.Set("User-Agent", call.UserAgent)
	}
	for k, v := range call.Headers {
		r.Header.Set(k, v)
	}
	c := newConv(l.model)
	for _, m := range call.Prompt {
		parts := make([]v2.Part, 0, len(m.Content))
		for _, p := range m.Content {
			part, ok, err := c.part(p)
			if err != nil {
				return nil, nil, nil, err
			}
			if ok && (m.Role != v1.MessageRoleSystem || part.Kind == v2.PartText) {
				parts = append(parts, part)
			}
		}
		if len(parts) == 0 {
			continue
		}
		if last := &parts[len(parts)-1]; last.Cache == nil { // v1 puts message-level hints on the last part
			last.Cache = cacheIn(m.ProviderOptions)
		}
		role := v2.RoleUser
		switch m.Role {
		case v1.MessageRoleSystem:
			r.System = append(r.System, parts...)
			continue
		case v1.MessageRoleAssistant:
			role = v2.RoleAssistant
		case v1.MessageRoleTool:
			role = v2.RoleTool
		}
		r.Messages = append(r.Messages, v2.Message{Role: role, Parts: parts})
	}
	for _, t := range call.Tools {
		ft, ok := t.(v1.FunctionTool)
		if !ok {
			warns = append(warns, v1.CallWarning{Type: v1.CallWarningTypeUnsupportedTool, Tool: t, Message: "provider-defined tools are not bridged"})
			continue
		}
		spec := v2.ToolSpec{Name: ft.Name, Description: ft.Description, Cache: cacheIn(ft.ProviderOptions)}
		if len(ft.InputSchema) > 0 {
			var err error
			if spec.Schema, err = json.Marshal(ft.InputSchema); err != nil {
				return nil, nil, nil, &v1.Error{Title: "invalid argument", Message: "tool " + ft.Name + ": " + err.Error(), Cause: err}
			}
		}
		r.Tools = append(r.Tools, spec)
	}
	if tc := call.ToolChoice; tc != nil {
		switch *tc {
		case v1.ToolChoiceAuto:
		case v1.ToolChoiceNone:
			r.ToolChoice.Mode = v2.ToolNone
		case v1.ToolChoiceRequired:
			r.ToolChoice.Mode = v2.ToolRequired
		default:
			r.ToolChoice = v2.ToolChoice{Mode: v2.ToolNamed, Name: string(*tc)}
		}
	}
	if l.prepare != nil {
		l.prepare(r, call)
		if r.Model != l.model { // reasoning made from v1 metadata belongs to the model actually asked
			for _, rs := range c.typed {
				api, _, _ := strings.Cut(rs.Producer, ":")
				rs.Producer = v2.ProducerOf(api, r.Model)
			}
		}
	}
	return r, warns, c.used, nil
}

// part converts one v1 message part; ok is false for parts v2 cannot take
// (provider-executed results, and calls with no carrier that still matches).
func (c *conv) part(p v1.MessagePart) (out v2.Part, ok bool, err error) {
	opts := p.Options()
	cache := cacheIn(opts)
	// Every call id in the history is taken, those of provider-executed
	// calls too, which return below without being recorded by name.
	if t, isCall := v1.AsMessagePart[v1.ToolCallPart](p); isCall {
		c.used[t.ToolCallID] = struct{}{}
	}
	k, _ := opts[carrierKey].(*carrier)
	if k.matches(p) { // exact v2 part: lossless
		out = k.P
		if cache != nil {
			out.Cache = cache
		}
		return out, true, nil
	}
	switch p.GetType() {
	case v1.ContentTypeText:
		t, _ := v1.AsMessagePart[v1.TextPart](p)
		out = v2.TextPart(t.Text)
	case v1.ContentTypeReasoning:
		t, _ := v1.AsMessagePart[v1.ReasoningPart](p)
		out = c.reasoning(t.Text, opts)
		if k != nil {
			// The text was edited since the response. What signed or
			// encrypted the original does not cover the edit, and
			// encrypted content would replay what was redacted.
			r := out.Reasoning
			r.Signature, r.Encrypted, r.ID = nil, nil, ""
		}
	case v1.ContentTypeFile:
		f, _ := v1.AsMessagePart[v1.FilePart](p)
		out = v2.FilePart(f.MediaType, f.Data)
		out.File.Name = f.Filename
	case v1.ContentTypeToolCall:
		t, _ := v1.AsMessagePart[v1.ToolCallPart](p)
		if t.ProviderExecuted {
			return out, false, nil // replays only through its carrier
		}
		c.call(t.ToolCallID, t.ToolName)
		call := v2.ToolCall{ID: t.ToolCallID, Name: t.ToolName, Input: jsontext.Value(t.Input)}
		switch {
		case t.Input == "":
			call.Input = jsontext.Value("{}")
		case !call.Input.IsValid():
			call.Input, _ = jsontext.AppendQuote(nil, t.Input)
			call.Invalid = true
		}
		out = v2.ToolCallPart(call)
	case v1.ContentTypeToolResult:
		t, _ := v1.AsMessagePart[v1.ToolResultPart](p)
		if t.ProviderExecuted {
			return out, false, nil
		}
		r := v2.ToolResult{CallID: t.ToolCallID, Name: c.names[t.ToolCallID]}
		if t.Output == nil { // nothing to report, but the call is answered
			out = v2.ToolResultPart(r)
			break
		}
		switch t.Output.GetType() {
		case v1.ToolResultContentTypeText:
			o, _ := v1.AsToolResultOutputType[v1.ToolResultOutputContentText](t.Output)
			r.Parts = []v2.Part{v2.TextPart(o.Text)}
		case v1.ToolResultContentTypeError:
			o, _ := v1.AsToolResultOutputType[v1.ToolResultOutputContentError](t.Output)
			r.IsError, r.Parts = true, []v2.Part{v2.TextPart("error")}
			if o.Error != nil {
				r.Parts[0].Text = o.Error.Error()
			}
		case v1.ToolResultContentTypeMedia:
			o, _ := v1.AsToolResultOutputType[v1.ToolResultOutputContentMedia](t.Output)
			data, err := base64.StdEncoding.DecodeString(o.Data)
			if err != nil {
				return out, false, &v1.Error{Title: "invalid argument", Message: "tool result media is not base64: " + err.Error(), Cause: err}
			}
			if o.Text != "" {
				r.Parts = append(r.Parts, v2.TextPart(o.Text))
			}
			r.Parts = append(r.Parts, v2.FilePart(o.MediaType, data))
		}
		out = v2.ToolResultPart(r)
	default:
		return out, false, nil // sources
	}
	out.Cache = cache
	return out, true, nil
}

// valid reports whether the field p's kind names is set; a model that
// breaks that would panic every consumer below.
func valid(p *v2.Part) bool {
	switch p.Kind {
	case v2.PartReasoning:
		return p.Reasoning != nil
	case v2.PartFile:
		return p.File != nil
	case v2.PartToolCall:
		return p.ToolCall != nil
	case v2.PartProvider:
		return p.Provider != nil
	}
	return true
}

// callID is the v1 id of part i: its index, or for a tool call or provider
// part its call id, replaced by a fresh UUID when the conversation already
// has a call with that id. v2's Gemini client numbers calls per response
// (call_1, call_2), so every step would otherwise reuse call_1 and v1's
// agent could not pair results with calls. No map back is kept: v1 files
// the result under the id it was given, and the same id reaches v2 on the
// call and on its result.
func callID(p *v2.Part, i int, used map[string]struct{}) string {
	var id string
	switch p.Kind {
	case v2.PartToolCall:
		id = p.ToolCall.ID
	case v2.PartProvider:
		id = p.Provider.Type + "-" + strconv.Itoa(i)
	default:
		return strconv.Itoa(i)
	}
	if _, dup := used[id]; dup || id == "" {
		id = uuid.NewString()
	}
	used[id] = struct{}{}
	return id
}

// sigOnly reports a Gemini signature part: v2 emits it before the part it
// signs, v1 stores it with that part's call id.
func sigOnly(p *v2.Part) bool {
	return p.Kind == v2.PartReasoning && p.Reasoning.Text == "" && len(p.Reasoning.Signature) > 0 && strings.HasPrefix(p.Reasoning.Producer, "generatecontent:")
}

// contentOut converts a response part; id is its callID, and toolID the id
// of the call a signature part belongs to.
func contentOut(p *v2.Part, id, toolID string) (v1.Content, bool) {
	switch p.Kind {
	case v2.PartText:
		return v1.TextContent{Text: p.Text}, true
	case v2.PartReasoning:
		return v1.ReasoningContent{Text: p.Reasoning.Text, ProviderMetadata: metaOut(p, toolID)}, true
	case v2.PartFile:
		return v1.FileContent{MediaType: p.File.MediaType, Data: p.File.Data}, len(p.File.Data) > 0
	case v2.PartToolCall:
		// Invalid stays unset: v1's agent judges the raw input itself, and
		// a flag set here would survive its repair, so that the repaired
		// call was never run.
		return v1.ToolCallContent{ToolCallID: id, ToolName: p.ToolCall.Name, Input: p.ToolCall.RawInput()}, true
	case v2.PartProvider:
		return v1.ToolCallContent{ToolCallID: id, ToolName: p.Provider.Type, Input: string(p.Provider.Data), ProviderExecuted: true, ProviderMetadata: metaOut(p, "")}, true
	}
	return nil, false
}

// sources is the v1 source of each citation of a text part that has a URL;
// v1 has nothing for the others. The ids are fresh, as v1's OpenAI
// provider's are: one URL may be cited many times.
func sources(p *v2.Part) []v1.SourceContent {
	if p.Kind != v2.PartText {
		return nil
	}
	var out []v1.SourceContent
	for _, a := range p.Annotations {
		if a.URL != "" {
			out = append(out, v1.SourceContent{SourceType: v1.SourceTypeURL, ID: uuid.NewString(), URL: a.URL, Title: a.Title})
		}
	}
	return out
}

// usageOut counts as v1's Anthropic and OpenAI providers do: InputTokens is
// the fresh input only, since v2's includes cache reads and writes, and
// Crush's contextTokens adds the cache tokens back. v1's Google provider
// reported PromptTokenCount, which already includes cached tokens, so
// Crush counted cache hits twice on Gemini. The bridge's count is the
// right one, and therefore changes Crush's Gemini numbers: input falls by
// the cached tokens and the context size with it.
func usageOut(u v2.Usage) v1.Usage {
	return v1.Usage{
		InputTokens: u.FreshInputTokens(), OutputTokens: u.OutputTokens, TotalTokens: u.InputTokens + u.OutputTokens,
		ReasoningTokens: u.ReasoningTokens, CacheCreationTokens: u.CacheWriteTokens, CacheReadTokens: u.CacheReadTokens,
	}
}

var finishes = [...]v1.FinishReason{
	v2.FinishStop: v1.FinishReasonStop, v2.FinishLength: v1.FinishReasonLength,
	v2.FinishToolCalls: v1.FinishReasonToolCalls, v2.FinishContentFilter: v1.FinishReasonContentFilter,
}

func finishOut(f v2.FinishReason) v1.FinishReason {
	if int(f) < len(finishes) && finishes[f] != "" {
		return finishes[f]
	}
	return v1.FinishReasonUnknown
}

// contextPatterns pull the token counts out of the messages providers
// send for an oversized prompt, the ones v1's providers parse (used and max
// are the capture groups, 0 for none).
var contextPatterns = [...]struct {
	re        *regexp.Regexp
	used, max int
}{
	{regexp.MustCompile(`prompt is too long:\s*(\d+)\s*tokens?\s*>\s*(\d+)\s*maximum`), 1, 2},
	{regexp.MustCompile(`maximum context length (?:is|of) (\d+) tokens.*?(?:resulted in|requested) ~?(\d+) tokens`), 2, 1},
	{regexp.MustCompile(`Range of input length should be \[\d+,\s*(\d+)\]`), 0, 1},
	{regexp.MustCompile(`Input length (\d+) exceeds the maximum allowed input length of (\d+) tokens`), 1, 2},
	{regexp.MustCompile(`The prompt is too long:\s*(\d+),\s*model maximum context length:\s*(\d+)`), 1, 2},
	{regexp.MustCompile(`maximum context length is (\d+) tokens, but the prompt contains (\d+) input tokens`), 2, 1},
	{regexp.MustCompile(`maximum context length is (\d+) tokens\. However, you requested \d+ output tokens and your prompt contains at least (\d+) input tokens`), 2, 1},
	{regexp.MustCompile(`maximum context length is (\d+) tokens\. However, your prompt contains (?:at least )?(\d+) input tokens, which exceeds this limit`), 2, 1},
	{regexp.MustCompile(`Input too long:\s*(\d+)\s*input tokens,\s*limit is\s*(\d+)`), 1, 2},
}

// errorType is the provider's own name for the failure as v1 reports it:
// the body's error.type, else its code (v2's Code prefers the code).
func errorType(fe *v2.Error) string {
	var b struct {
		Error struct {
			Type string
			Code any
		}
	}
	if json.Unmarshal(fe.Body, &b) == nil {
		code, _ := b.Error.Code.(string)
		return cmp.Or(b.Error.Type, code, fe.Code)
	}
	return fe.Code
}

// title names what the error describes, as v1's providers do: the status,
// else the payload's type (Anthropic's 529 has no status text), and for an
// error inside a 200 stream the type or a generic title.
func title(fe *v2.Error, status int, typ string) string {
	named := func() string {
		switch typ {
		case "overloaded_error":
			return "provider overloaded"
		case "rate_limit_error":
			return "rate limit exceeded"
		case "":
			return "provider stream error"
		}
		return strings.ReplaceAll(typ, "_", " ")
	}
	switch {
	case status/100 == 2 && fe.API == "messages":
		return named()
	case status/100 == 2:
		return "stream error"
	}
	if t := v1.ErrorTitleForStatusCode(status); t != "" {
		return t
	}
	switch {
	case typ != "":
		return named()
	case fe.Kind == v2.ErrTransient:
		return "stream transport error"
	}
	return "provider request failed"
}

// maxChain bounds the walk of an error chain; a real one is a handful of
// links.
const maxChain = 64

// classify returns the *v2.Error that says what err is: the first in its
// chain with a known Kind, else the outermost, nil when there is none. So,
// as with v2.KindOf, a middleware's unclassified wrapper does not hide a
// rate limit. A nil *v2.Error is skipped, and a chain that loops is cut off,
// which errors.Is and As would follow forever: hence noFinish, whether
// v2.ErrNoFinish is in the chain, is found here too.
func classify(err error) (fe *v2.Error, noFinish bool) {
	var outer, known *v2.Error
	queue := []error{err}
	for n := 0; len(queue) > 0 && n < maxChain; n++ {
		e := queue[0]
		queue = queue[1:]
		noFinish = noFinish || e == v2.ErrNoFinish
		if x, ok := e.(*v2.Error); ok {
			if x == nil {
				continue
			}
			outer = cmp.Or(outer, x)
			if x.Kind != v2.ErrUnknown {
				known = cmp.Or(known, x)
			}
		}
		switch x := e.(type) {
		case interface{ Unwrap() error }:
			queue = append(queue, x.Unwrap())
		case interface{ Unwrap() []error }:
			queue = append(queue, x.Unwrap()...)
		}
	}
	return cmp.Or(known, outer), noFinish
}

// mapErr gives a v2 error the v1 shape: a *v1.ProviderError whose Cause
// keeps the *v2.Error, so errors.Is(err, v2.ErrRateLimit) still works. A
// cancellation returns as the bare context error, as v1's providers do.
// midStream is an error after the response began: v1 reports those with
// the 200 of the response that carried them.
func mapErr(err error, midStream bool) error {
	fe, noFinish := classify(err)
	if noFinish {
		return v1.NewIncompleteStreamError()
	}
	if fe == nil {
		return err
	}
	if fe.Kind == v2.ErrCanceled && fe.Cause != nil {
		return fe.Cause
	}
	status, typ := fe.Status, errorType(fe)
	if midStream && status == 0 {
		status = 200
	}
	hdr := make(map[string]string, 2*len(fe.Header))
	for k, v := range fe.Header {
		if len(v) == 0 {
			continue
		}
		hdr[k] = v[len(v)-1]
		if lk := strings.ToLower(k); lk != k {
			hdr[lk] = v[len(v)-1]
		}
	}
	// v1's retry reads only headers: give it a wait that came another way.
	_, after := hdr["retry-after"]
	_, afterMS := hdr["retry-after-ms"]
	if fe.RetryAfter > 0 && !after && !afterMS {
		secs := int64(fe.RetryAfter / time.Second)
		if fe.RetryAfter%time.Second != 0 {
			secs++
		}
		hdr["Retry-After"] = strconv.FormatInt(secs, 10)
		hdr["retry-after"] = hdr["Retry-After"]
	}
	pe := &v1.ProviderError{
		Title:              title(fe, status, typ),
		Message:            cmp.Or(fe.Message, fe.Error()),
		Cause:              err,
		StatusCode:         status,
		ResponseHeaders:    hdr,
		ResponseBody:       fe.Body,
		ContextTooLargeErr: fe.Kind == v2.ErrContextOverflow,
		AuthError:          fe.Kind == v2.ErrAuth && fe.Status == 0, // local credential failure; a 401 already counts
		TransientError:     fe.Retryable() || v1.TransientStreamErrorTypes[typ],
		ErrorType:          typ,
		RequestID:          fe.RequestID,
	}
	for _, p := range contextPatterns {
		if m := p.re.FindStringSubmatch(fe.Message); m != nil {
			pe.ContextTooLargeErr = true
			if p.used > 0 {
				pe.ContextUsedTokens, _ = strconv.Atoi(m[p.used])
			}
			pe.ContextMaxTokens, _ = strconv.Atoi(m[p.max])
			break
		}
	}
	return pe
}
