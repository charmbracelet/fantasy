package agent

import (
	"encoding/json/jsontext"
	"slices"

	"charm.land/fantasy/v2"
)

// clonePart returns a deep copy of p: its pointed-to Reasoning, File,
// ToolCall, ToolResult and Provider values (with their byte slices),
// Cache and Annotations (with their Raw bytes) are copied too.
func clonePart(p fantasy.Part) fantasy.Part {
	if p.Cache != nil {
		c := *p.Cache
		p.Cache = &c
	}
	if p.Reasoning != nil {
		r := *p.Reasoning
		r.Signature = slices.Clone(r.Signature)
		r.Encrypted = slices.Clone(r.Encrypted)
		p.Reasoning = &r
	}
	if p.File != nil {
		f := *p.File
		f.Data = slices.Clone(f.Data)
		p.File = &f
	}
	if p.ToolCall != nil {
		c := cloneToolCall(*p.ToolCall)
		p.ToolCall = &c
	}
	if p.ToolResult != nil {
		r := cloneToolResult(*p.ToolResult)
		p.ToolResult = &r
	}
	if p.Provider != nil {
		pr := *p.Provider
		pr.Data = slices.Clone(pr.Data)
		p.Provider = &pr
	}
	if p.Annotations != nil {
		// Raw bytes included: State and the events own separate copies.
		p.Annotations = slices.Clone(p.Annotations)
		for i := range p.Annotations {
			p.Annotations[i].Raw = slices.Clone(p.Annotations[i].Raw)
		}
	}
	return p
}

func cloneParts(parts []fantasy.Part) []fantasy.Part {
	out := slices.Clone(parts)
	for i := range out {
		out[i] = clonePart(out[i])
	}
	return out
}

func cloneMessage(m fantasy.Message) fantasy.Message {
	m.Parts = cloneParts(m.Parts)
	return m
}

func cloneToolCall(c fantasy.ToolCall) fantasy.ToolCall {
	c.Input = slices.Clone(c.Input)
	return c
}

func cloneToolCalls(calls []fantasy.ToolCall) []fantasy.ToolCall {
	out := slices.Clone(calls)
	for i := range out {
		out[i] = cloneToolCall(out[i])
	}
	return out
}

func cloneToolResult(r fantasy.ToolResult) fantasy.ToolResult {
	r.Parts = cloneParts(r.Parts)
	return r
}

func cloneToolResults(results []fantasy.ToolResult) []fantasy.ToolResult {
	out := slices.Clone(results)
	for i := range out {
		out[i] = cloneToolResult(out[i])
	}
	return out
}

func cloneResponse(r *fantasy.Response) *fantasy.Response {
	if r == nil {
		return nil
	}
	c := *r
	c.Message = cloneMessage(c.Message)
	c.Info.Header = c.Info.Header.Clone()
	c.Info.Trailer = c.Info.Trailer.Clone()
	c.Info.Extra = cloneExtra(c.Info.Extra)
	return &c
}

// cloneExtra copies a ResponseInfo.Extra map and its JSON values.
func cloneExtra(m map[string]jsontext.Value) map[string]jsontext.Value {
	if m == nil {
		return nil
	}
	c := make(map[string]jsontext.Value, len(m))
	for k, v := range m {
		c[k] = slices.Clone(v)
	}
	return c
}
