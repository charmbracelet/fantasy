package converse

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/reqdec"
	"charm.land/fantasy/v2/internal/servercodec"
)

// inferenceConfig decodes the portable sampling parameters. A zero
// maxTokens carries nothing, as an absent one.
func (d *requestDecoder) inferenceConfig() {
	d.With("inferenceConfig", d.Raw(), func(member string) {
		switch member {
		case "maxTokens":
			d.hasMaxTokens = true
			n, ok := d.Int()
			switch {
			case !ok:
			case n < 0:
				d.Fail(d.At, "maxTokens must not be negative")
			case n > 1<<31:
				d.Fail(d.At, "maxTokens is too large")
			case n > 0:
				d.req.MaxTokens = int(n)
			}
		case "temperature":
			d.req.Temperature = d.Number(d.At, false)
		case "topP":
			d.req.TopP = d.Number(d.At, false)
		case "stopSequences":
			if d.null() {
				return
			}
			if v := d.Raw(); v.Kind() != '[' {
				d.Fail(d.At, "stopSequences must be an array")
			} else {
				d.each(d.At, v, func(at string, e jsontext.Value) {
					if s := d.Text(at, e); s == "" {
						d.Fail(at, "a stop sequence must be a non-empty string")
					} else {
						d.req.Stop = append(d.req.Stop, s)
					}
				})
			}
		default:
			d.Fail(d.At, "inferenceConfig member "+member+" cannot be represented")
		}
	}, true)
}

// toolConfig decodes toolConfig; toolChoice is kept for finish, where the
// tools are known.
func (d *requestDecoder) toolConfig() {
	var tools jsontext.Value
	d.With("toolConfig", d.Raw(), func(member string) {
		switch member {
		case "tools":
			if !d.null() {
				tools = d.Raw()
			}
		case "toolChoice":
			if !d.null() {
				d.rawToolChoice = d.Raw()
			}
		default:
			d.Fail(d.At, "toolConfig member "+member+" cannot be represented")
		}
	}, true)
	if d.Err == nil && tools != nil {
		if tools.Kind() != '[' {
			d.Fail("toolConfig.tools", "tools must be an array")
			return
		}
		d.toolList(tools)
	}
}

// toolList decodes the tools array: a toolSpec, or a cachePoint marking the
// toolSpec before it. Other tool types (systemTool) cannot be carried.
func (d *requestDecoder) toolList(v jsontext.Value) {
	var marked *fantasy.ToolSpec
	d.each("toolConfig.tools", v, func(at string, e jsontext.Value) {
		var spec, cache jsontext.Value
		d.With(at, e, func(member string) {
			switch member {
			case "toolSpec":
				if !d.null() {
					spec = d.Raw()
				}
			case "cachePoint":
				if !d.null() {
					cache = d.Raw()
				}
			default:
				d.Fail(d.At, "tool member "+member+" cannot be represented")
			}
		}, true)
		switch {
		case d.Err != nil:
		case spec != nil && cache != nil:
			d.Fail(at, "a tool holds a toolSpec or a cachePoint, not both")
		case spec != nil:
			t := d.toolSpec(at+".toolSpec", spec)
			if d.Err != nil {
				return
			}
			d.req.Tools = append(d.req.Tools, t)
			d.tools++
			marked = &d.req.Tools[len(d.req.Tools)-1]
		case cache != nil:
			if marked == nil {
				d.Fail(at, "a cachePoint must follow the toolSpec it marks")
				return
			}
			marked.Cache = d.cachePoint(at, cache)
			marked = nil
		}
	})
}

// toolSpec decodes a client tool; members this package does not model
// (strict, ...) travel in ToolSpec.Extra.
func (d *requestDecoder) toolSpec(where string, v jsontext.Value) fantasy.ToolSpec {
	var t fantasy.ToolSpec
	var schema jsontext.Value
	d.With(where, v, func(member string) {
		switch member {
		case "name":
			t.Name = d.StrRequired()
		case "description":
			if !d.null() {
				t.Description = d.StrRequired()
			}
		case "inputSchema":
			if !d.null() {
				schema = d.inputSchema(d.At, d.Raw())
			}
		default:
			if raw := d.Raw(); d.RawOK(d.At, raw) {
				jsonr.ExtraValueKey(&t.Extra, member, raw)
			}
		}
	}, true)
	switch {
	case d.Err != nil:
	case t.Name == "":
		d.Fail(where+".name", "toolSpec requires a name")
	case len(schema) == 0:
		d.Fail(where+".inputSchema", "a toolSpec requires an inputSchema with a json schema")
	default:
		t.Schema = schema
	}
	return t
}

// inputSchema returns the json member of an inputSchema object.
func (d *requestDecoder) inputSchema(where string, v jsontext.Value) jsontext.Value {
	var schema jsontext.Value
	members := 0
	d.With(where, v, func(member string) {
		members++
		switch {
		case member != "json":
			d.Fail(d.At, "inputSchema member "+member+" cannot be represented")
		case d.null():
			d.Fail(d.At, "inputSchema requires a json schema")
		default:
			schema = d.Raw()
			if d.Err == nil && jsonr.HasDuplicateNames(schema) {
				d.Fail(d.At, "a value of inputSchema.json repeats an object member name, which cannot be passed through")
			}
		}
	}, true)
	if d.Err == nil && members == 0 {
		d.Fail(where, "inputSchema requires a json schema")
	}
	return schema
}

// toolChoice decodes toolChoice once the tools are known. auto and any are
// members whose presence is the value, {}.
func (d *requestDecoder) toolChoice(v jsontext.Value) {
	const where = "toolConfig.toolChoice"
	var mode fantasy.ToolChoiceMode
	var name, anyAt string
	members := 0
	d.With(where, v, func(member string) {
		members++
		switch member {
		case "auto", "any":
			if d.null() {
				members-- // an absent member
				return
			}
			if value := d.Raw(); !servercodec.IsEmptyObject(value) {
				d.Fail(d.At, member+" is a member whose presence is the value: it must be an empty object")
				return
			}
			if member == "auto" {
				mode = fantasy.ToolAuto
			} else {
				mode = fantasy.ToolRequired
				anyAt = d.At
			}
		case "tool":
			if d.null() {
				members--
				return
			}
			d.With(d.At, d.Raw(), func(member string) {
				if member != "name" {
					d.Fail(d.At, "tool member "+member+" cannot be represented")
					return
				}
				name = d.StrRequired()
			}, true)
			mode = fantasy.ToolNamed
		default:
			d.Fail(d.At, "toolChoice member "+member+" cannot be represented")
		}
	}, true)
	switch {
	case d.Err != nil:
		return
	case members != 1:
		d.Fail(where, "toolChoice must hold exactly one of auto, any and tool")
		return
	}
	switch mode {
	case fantasy.ToolRequired:
		if !d.fam.takesAnyToolChoice(d.model) {
			d.Fail(anyAt, "toolChoice any is documented for Claude, Nova and Mistral Large only; "+d.model+" would not be sent it")
		}
	case fantasy.ToolNamed:
		if name == "" {
			d.Fail(where+".tool", "tool choice of type tool requires a name")
			return
		}
		d.req.ToolChoice.Name = name
	}
	if d.Err != nil {
		return
	}
	if !d.toolBlocks && d.tools == 0 {
		// Without a tool block or a tool, the client sends no toolConfig at
		// all, and the choice with it.
		d.Fail(where, "toolChoice requires tools")
		return
	}
	d.req.ToolChoice.Mode = mode
}

// outputConfig decodes a JSON schema output format. Anything else (another
// format, a description on the schema) stays whole in Options.Extra.
func (d *requestDecoder) outputConfig(v jsontext.Value) {
	var textFormat jsontext.Value
	d.With("outputConfig", v, func(member string) {
		switch member {
		case "textFormat":
			if !d.null() {
				textFormat = d.Raw()
			}
		default:
			d.Raw() // read past: the whole member stays in Extra
		}
	}, true)
	if d.Err != nil || textFormat == nil {
		d.keepOutput(v)
		return
	}
	var typ string
	var structure jsontext.Value
	members := 0
	d.With("outputConfig.textFormat", textFormat, func(member string) {
		members++
		switch member {
		case "type":
			typ = d.StrRequired()
		case "structure":
			structure = d.Raw()
		}
	}, true)
	if typ != "json_schema" || members != 2 || structure == nil {
		d.keepOutput(v)
		return
	}
	var jsonSchema jsontext.Value
	members = 0
	d.With("outputConfig.textFormat.structure", structure, func(member string) {
		members++
		if member == "jsonSchema" {
			jsonSchema = d.Raw()
		}
	}, true)
	if members != 1 || jsonSchema == nil {
		d.keepOutput(v)
		return
	}
	var schema, name jsontext.Value
	members = 0
	d.With("outputConfig.textFormat.structure.jsonSchema", jsonSchema, func(member string) {
		members++
		switch member {
		case "schema":
			schema = d.Raw()
		case "name":
			name = d.Raw()
		}
	}, true)
	// A name that is null or empty is not written back, and a member the
	// schema shape does not model (description) has no place: either keeps
	// the whole outputConfig as it was.
	if members > 2 || schema == nil || schema.Kind() != '"' || name.Kind() != 0 && (name.Kind() != '"' || len(name) == 2) {
		d.keepOutput(v)
		return
	}
	o := &fantasy.OutputSchema{Schema: jsontext.Value(d.Text(d.At, schema))}
	if name.Kind() == '"' {
		o.Name = d.Text(d.At, name)
	}
	if len(o.Schema) == 0 {
		d.Fail(d.At, "a JSON schema output requires a schema")
		return
	}
	d.req.Output = o
}

// keepOutput leaves an outputConfig this package cannot model whole.
func (d *requestDecoder) keepOutput(v jsontext.Value) {
	d.Extra("outputConfig", v, &d.opts.Extra)
}

// fields decodes additionalModelRequestFields. The members the client
// derives for the model's family become Request.Reasoning and TopK; the
// rest travel in *Options.AdditionalModelRequestFields.
func (d *requestDecoder) fields(v jsontext.Value) {
	d.With("additionalModelRequestFields", v, func(member string) {
		if d.derived(member) {
			return
		}
		if raw := d.Raw(); d.RawOK(d.At, raw) {
			if d.opts.AdditionalModelRequestFields == nil {
				d.opts.AdditionalModelRequestFields = make(map[string]jsontext.Value)
			}
			d.opts.AdditionalModelRequestFields[member] = raw
		}
	}, true)
}

// derived decodes a member the client derives for the model's family, and
// reports whether member is one.
func (d *requestDecoder) derived(member string) bool {
	switch d.fam {
	case familyAnthropic:
		switch member {
		case "thinking":
			d.thinking()
			return true
		case "top_k":
			d.topK(d.At)
			return true
		}
	case familyMistral:
		if member == "top_k" {
			d.topK(d.At)
			return true
		}
	case familyNova, familyNova2:
		if member == "inferenceConfig" {
			d.With(d.At, d.Raw(), func(member string) {
				if member != "topK" {
					d.Fail(d.At, "additionalModelRequestFields.inferenceConfig member "+member+" cannot be represented: the client writes topK only")
					return
				}
				d.topK(d.At)
			}, true)
			return true
		}
		if familyNova2 == d.fam && member == "reasoningConfig" {
			d.With(d.At, d.Raw(), func(member string) {
				switch member {
				case "type":
					if typ := d.StrRequired(); typ != "enabled" {
						d.Fail(d.At, "unsupported reasoningConfig type "+typ)
					}
				case "maxReasoningEffort":
					if d.null() {
						return // null is an absent effort
					}
					level := d.StrRequired()
					if e := decodeEffort(level); effortLevel(e) != level {
						d.Fail(d.At, "unsupported maxReasoningEffort "+level)
					} else if d.Err == nil {
						d.req.Reasoning = &fantasy.ReasoningConfig{Effort: e}
					}
				default:
					d.Fail(d.At, "reasoningConfig member "+member+" cannot be represented")
				}
			}, true)
			return true
		}
	case familyGPTOSS:
		if member == "reasoning_effort" {
			if d.null() {
				return true // null is an absent effort
			}
			level := d.StrRequired()
			if e := decodeEffort(level); effortLevel(e) != level {
				d.Fail(d.At, "unsupported reasoning_effort "+level)
			} else if d.Err == nil {
				d.req.Reasoning = &fantasy.ReasoningConfig{Effort: e}
			}
			return true
		}
	}
	return false
}

// thinking decodes Claude thinking: enabled with its budget, or disabled.
func (d *requestDecoder) thinking() {
	var typ string
	var budget int64
	hasBudget := false
	d.With(d.At, d.Raw(), func(member string) {
		switch member {
		case "type":
			typ = d.StrRequired()
		case "budget_tokens":
			if !d.null() { // null is an absent budget
				budget, hasBudget = d.Int()
			}
		default:
			d.Fail(d.At, "thinking member "+member+" cannot be represented")
		}
	}, true)
	switch typ {
	case "enabled":
		if d.Err == nil && (!hasBudget || budget <= 0) {
			d.Fail(d.At+".budget_tokens", "enabled thinking requires a positive budget_tokens")
			return
		}
		d.req.Reasoning = &fantasy.ReasoningConfig{Budget: int(budget)}
	case "disabled":
		if d.Err == nil && hasBudget {
			d.Fail(d.At+".budget_tokens", "disabled thinking takes no budget_tokens")
			return
		}
		d.req.Reasoning = &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}
	default:
		d.Fail(d.At+".type", "unsupported thinking type "+typ)
	}
}

// topK reads an integer top_k; null leaves the option unset.
func (d *requestDecoder) topK(where string) {
	if d.null() {
		return
	}
	if n, ok := d.Int(); ok && d.Err == nil {
		if n > 1<<31 || n < 0 {
			d.Fail(where, "top_k must not be negative")
			return
		}
		d.req.TopK = new(int)
		*d.req.TopK = int(n)
	}
}

// decodeEffort maps a reasoning level to an effort; a level the client
// would spell differently (see effortLevel) maps to EffortAuto, which
// the callers refuse.
func decodeEffort(level string) fantasy.Effort {
	e, _ := reqdec.ParseEffort(level)
	return e
}

// samplers applies what Claude thinking needs: no sampler, since the API
// rejects one, and a maxTokens above the budget, since the client would
// otherwise invent one.
func (d *requestDecoder) samplers() {
	rc := d.req.Reasoning
	if d.fam != familyAnthropic || rc == nil || rc.Budget == 0 {
		return
	}
	for _, s := range []struct {
		name string
		v    *float64
	}{
		{"inferenceConfig.temperature", d.req.Temperature},
		{"inferenceConfig.topP", d.req.TopP},
	} {
		if s.v != nil {
			d.Fail(s.name, "Claude with thinking on takes no "+s.name[len("inferenceConfig."):]+" or topP: the API rejects it")
			return
		}
	}
	if !d.hasMaxTokens || d.req.MaxTokens <= rc.Budget {
		d.Fail("inferenceConfig.maxTokens", "thinking needs an inferenceConfig.maxTokens above its budget; the client would otherwise invent one")
	}
}
