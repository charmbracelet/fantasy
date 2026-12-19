package v1compat

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"strings"

	v1 "charm.land/fantasy"
	v2 "charm.land/fantasy/v2"
)

// request converts a v1 Call. The warnings name what v2 cannot carry.
func (l *lm) request(call v1.Call) (*v2.Request, []v1.CallWarning, error) {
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
	names := map[string]string{} // tool call id -> name, for v1 results that carry no name
	for _, m := range call.Prompt {
		parts := make([]v2.Part, 0, len(m.Content))
		for _, p := range m.Content {
			part, ok, err := partIn(p, l.model, names)
			if err != nil {
				return nil, nil, err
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
				return nil, nil, &v1.Error{Title: "invalid argument", Message: "tool " + ft.Name + ": " + err.Error(), Cause: err}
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
	}
	return r, warns, nil
}

// partIn converts one v1 message part; ok is false for parts v2 cannot
// take (provider-executed results, calls with no carrier).
func partIn(p v1.MessagePart, model string, names map[string]string) (out v2.Part, ok bool, err error) {
	opts := p.Options()
	if c, isCarrier := opts[carrierKey].(*carrier); isCarrier { // exact v2 part: lossless
		return c.P, true, nil
	}
	cache := cacheIn(opts)
	switch p.GetType() {
	case v1.ContentTypeText:
		t, _ := v1.AsMessagePart[v1.TextPart](p)
		out = v2.TextPart(t.Text)
	case v1.ContentTypeReasoning:
		t, _ := v1.AsMessagePart[v1.ReasoningPart](p)
		out = reasoningIn(t.Text, opts, model)
	case v1.ContentTypeFile:
		f, _ := v1.AsMessagePart[v1.FilePart](p)
		out = v2.FilePart(f.MediaType, f.Data)
		out.File.Name = f.Filename
	case v1.ContentTypeToolCall:
		t, _ := v1.AsMessagePart[v1.ToolCallPart](p)
		if t.ProviderExecuted {
			return out, false, nil // replays only through its carrier
		}
		names[t.ToolCallID] = t.ToolName
		c := v2.ToolCall{ID: t.ToolCallID, Name: t.ToolName, Input: jsontext.Value(t.Input)}
		switch {
		case t.Input == "":
			c.Input = jsontext.Value("{}")
		case !c.Input.IsValid():
			c.Input, _ = jsontext.AppendQuote(nil, t.Input)
			c.Invalid = true
		}
		out = v2.ToolCallPart(c)
	case v1.ContentTypeToolResult:
		t, _ := v1.AsMessagePart[v1.ToolResultPart](p)
		if t.ProviderExecuted {
			return out, false, nil
		}
		r := v2.ToolResult{CallID: t.ToolCallID, Name: names[t.ToolCallID]}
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

// contentOut converts a response part. i makes ids for provider parts.
func contentOut(p *v2.Part, i int) (v1.Content, bool) {
	switch p.Kind {
	case v2.PartText:
		return v1.TextContent{Text: p.Text}, true
	case v2.PartReasoning:
		return v1.ReasoningContent{Text: p.Reasoning.Text, ProviderMetadata: metaOut(p)}, true
	case v2.PartFile:
		return v1.FileContent{MediaType: p.File.MediaType, Data: p.File.Data}, len(p.File.Data) > 0
	case v2.PartToolCall:
		c := p.ToolCall
		return v1.ToolCallContent{ToolCallID: c.ID, ToolName: c.Name, Input: inputOut(c), Invalid: c.Invalid}, true
	case v2.PartProvider:
		return v1.ToolCallContent{ToolCallID: p.Provider.Type + "-" + strconv.Itoa(i), ToolName: p.Provider.Type, Input: string(p.Provider.Data), ProviderExecuted: true, ProviderMetadata: metaOut(p)}, true
	}
	return nil, false
}

// inputOut is a call's arguments as v1 text: an invalid call's raw text
// (v2 keeps it as a JSON string), not its quoted form.
func inputOut(c *v2.ToolCall) string {
	if c.Invalid {
		var s string
		if json.Unmarshal(c.Input, &s) == nil {
			return s
		}
	}
	return string(c.Input)
}

// usageOut: v2's InputTokens includes cache tokens, v1's excludes them.
func usageOut(u v2.Usage) v1.Usage {
	return v1.Usage{InputTokens: u.FreshInputTokens(), OutputTokens: u.OutputTokens, TotalTokens: u.InputTokens + u.OutputTokens,
		ReasoningTokens: u.ReasoningTokens, CacheCreationTokens: u.CacheWriteTokens, CacheReadTokens: u.CacheReadTokens}
}

var finishes = [...]v1.FinishReason{v2.FinishStop: v1.FinishReasonStop, v2.FinishLength: v1.FinishReasonLength,
	v2.FinishToolCalls: v1.FinishReasonToolCalls, v2.FinishContentFilter: v1.FinishReasonContentFilter}

func finishOut(f v2.FinishReason) v1.FinishReason {
	if int(f) < len(finishes) && finishes[f] != "" {
		return finishes[f]
	}
	return v1.FinishReasonUnknown
}

// mapErr gives a v2 error the v1 shape: a *v1.ProviderError whose Cause
// keeps the *v2.Error, so errors.Is(err, v2.ErrRateLimit) still works. A
// cancellation returns as the bare context error, as v1's providers do.
func mapErr(err error) error {
	if errors.Is(err, v2.ErrNoFinish) {
		return v1.NewIncompleteStreamError()
	}
	fe, ok := errors.AsType[*v2.Error](err)
	if !ok {
		return err
	}
	if fe.Kind == v2.ErrCanceled && fe.Cause != nil {
		return fe.Cause
	}
	hdr := make(map[string]string, 2*len(fe.Header))
	for k, v := range fe.Header {
		if len(v) > 0 {
			hdr[k], hdr[strings.ToLower(k)] = v[len(v)-1], v[len(v)-1]
		}
	}
	return &v1.ProviderError{
		Title:              cmp.Or(v1.ErrorTitleForStatusCode(fe.Status), fe.Kind.String()),
		Message:            cmp.Or(fe.Message, fe.Error()),
		Cause:              err,
		StatusCode:         fe.Status,
		ResponseHeaders:    hdr,
		ResponseBody:       fe.Body,
		ContextTooLargeErr: fe.Kind == v2.ErrContextOverflow,
		AuthError:          fe.Kind == v2.ErrAuth && fe.Status == 0, // local credential failure; a 401 already counts
		TransientError:     fe.Retryable(),
		ErrorType:          fe.Code,
		RequestID:          fe.RequestID,
	}
}
