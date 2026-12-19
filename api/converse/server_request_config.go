package converse

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// inferenceConfig decodes the portable sampling parameters. A zero
// maxTokens carries nothing, as an absent one.
func (d *requestDecoder) inferenceConfig() {
	d.with("inferenceConfig", d.raw(), func(member string) {
		switch member {
		case "maxTokens":
			d.hasMaxTokens = true
			n, ok := d.integer()
			switch {
			case !ok:
			case n < 0:
				d.fail(d.at, "maxTokens must not be negative")
			case n > 1<<31:
				d.fail(d.at, "maxTokens is too large")
			case n > 0:
				d.req.MaxTokens = int(n)
			}
		case "temperature":
			d.req.Temperature = d.number()
		case "topP":
			d.req.TopP = d.number()
		case "stopSequences":
			if d.null() {
				return
			}
			if v := d.raw(); v.Kind() != '[' {
				d.fail(d.at, "stopSequences must be an array")
			} else {
				d.each(d.at, v, func(at string, e jsontext.Value) {
					if s := d.text(at, e); s == "" {
						d.fail(at, "a stop sequence must be a non-empty string")
					} else {
						d.req.Stop = append(d.req.Stop, s)
					}
				})
			}
		default:
			d.fail(d.at, "inferenceConfig member "+member+" cannot be represented")
		}
	})
}

// toolConfig decodes toolConfig; toolChoice is kept for finish, where the
// tools are known.
func (d *requestDecoder) toolConfig() {
	var tools jsontext.Value
	d.with("toolConfig", d.raw(), func(member string) {
		switch member {
		case "tools":
			if !d.null() {
				tools = d.raw()
			}
		case "toolChoice":
			if !d.null() {
				d.rawToolChoice = d.raw()
			}
		default:
			d.fail(d.at, "toolConfig member "+member+" cannot be represented")
		}
	})
	if d.err == nil && tools != nil {
		if tools.Kind() != '[' {
			d.fail("toolConfig.tools", "tools must be an array")
			return
		}
		d.toolList(tools)
	}
}

// tools decodes the tools array: a toolSpec, or a cachePoint marking the
// toolSpec before it. Other tool types (systemTool) cannot be carried.
func (d *requestDecoder) toolList(v jsontext.Value) {
	var marked *fantasy.ToolSpec
	d.each("toolConfig.tools", v, func(at string, e jsontext.Value) {
		var spec, cache jsontext.Value
		d.with(at, e, func(member string) {
			switch member {
			case "toolSpec":
				if !d.null() {
					spec = d.raw()
				}
			case "cachePoint":
				if !d.null() {
					cache = d.raw()
				}
			default:
				d.fail(d.at, "tool member "+member+" cannot be represented")
			}
		})
		switch {
		case d.err != nil:
		case spec != nil && cache != nil:
			d.fail(at, "a tool holds a toolSpec or a cachePoint, not both")
		case spec != nil:
			t := d.toolSpec(at+".toolSpec", spec)
			if d.err != nil {
				return
			}
			d.req.Tools = append(d.req.Tools, t)
			d.tools++
			marked = &d.req.Tools[len(d.req.Tools)-1]
		case cache != nil:
			if marked == nil {
				d.fail(at, "a cachePoint must follow the toolSpec it marks")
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
	d.with(where, v, func(member string) {
		switch member {
		case "name":
			t.Name = d.str()
		case "description":
			if !d.null() {
				t.Description = d.str()
			}
		case "inputSchema":
			if !d.null() {
				schema = d.inputSchema(d.at, d.raw())
			}
		default:
			if raw := d.raw(); d.rawOK(d.at, raw) {
				jsonr.ExtraValueKey(&t.Extra, member, raw)
			}
		}
	})
	switch {
	case d.err != nil:
	case t.Name == "":
		d.fail(where+".name", "toolSpec requires a name")
	case len(schema) == 0:
		d.fail(where+".inputSchema", "a toolSpec requires an inputSchema with a json schema")
	default:
		t.Schema = schema
	}
	return t
}

// inputSchema returns the json member of an inputSchema object.
func (d *requestDecoder) inputSchema(where string, v jsontext.Value) jsontext.Value {
	var schema jsontext.Value
	members := 0
	d.with(where, v, func(member string) {
		members++
		switch {
		case member != "json":
			d.fail(d.at, "inputSchema member "+member+" cannot be represented")
		case d.null():
			d.fail(d.at, "inputSchema requires a json schema")
		default:
			schema = d.raw()
			if d.err == nil && jsonr.HasDuplicateNames(schema) {
				d.fail(d.at, "a value of inputSchema.json repeats an object member name, which cannot be passed through")
			}
		}
	})
	if d.err == nil && members == 0 {
		d.fail(where, "inputSchema requires a json schema")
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
	d.with(where, v, func(member string) {
		members++
		switch member {
		case "auto", "any":
			if d.null() {
				members-- // an absent member
				return
			}
			if value := d.raw(); !emptyObject(value) {
				d.fail(d.at, member+" is a member whose presence is the value: it must be an empty object")
				return
			}
			if member == "auto" {
				mode = fantasy.ToolAuto
			} else {
				mode = fantasy.ToolRequired
				anyAt = d.at
			}
		case "tool":
			if d.null() {
				members--
				return
			}
			d.with(d.at, d.raw(), func(member string) {
				if member != "name" {
					d.fail(d.at, "tool member "+member+" cannot be represented")
					return
				}
				name = d.str()
			})
			mode = fantasy.ToolNamed
		default:
			d.fail(d.at, "toolChoice member "+member+" cannot be represented")
		}
	})
	switch {
	case d.err != nil:
		return
	case members != 1:
		d.fail(where, "toolChoice must hold exactly one of auto, any and tool")
		return
	}
	switch mode {
	case fantasy.ToolRequired:
		if !d.fam.takesAnyToolChoice(d.model) {
			d.fail(anyAt, "toolChoice any is documented for Claude, Nova and Mistral Large only; "+d.model+" would not be sent it")
		}
	case fantasy.ToolNamed:
		if name == "" {
			d.fail(where+".tool", "tool choice of type tool requires a name")
			return
		}
		d.req.ToolChoice.Name = name
	}
	if d.err != nil {
		return
	}
	if !d.toolBlocks && d.tools == 0 {
		// Without a tool block or a tool, the client sends no toolConfig at
		// all, and the choice with it.
		d.fail(where, "toolChoice requires tools")
		return
	}
	d.req.ToolChoice.Mode = mode
}

// emptyObject reports whether v is an object with no members. v is valid
// JSON from the decoder, so only whitespace can sit between the braces of
// an empty one ({ } is as empty as {}).
func emptyObject(v jsontext.Value) bool {
	if v.Kind() != '{' {
		return false
	}
	for _, c := range v[1 : len(v)-1] {
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return false
		}
	}
	return true
}

// outputConfig decodes a JSON schema output format. Anything else (another
// format, a description on the schema) stays whole in Request.Extra.
func (d *requestDecoder) outputConfig(v jsontext.Value) {
	var textFormat jsontext.Value
	d.with("outputConfig", v, func(member string) {
		switch member {
		case "textFormat":
			if !d.null() {
				textFormat = d.raw()
			}
		default:
			d.raw() // read past: the whole member stays in Extra
		}
	})
	if d.err != nil || textFormat == nil {
		d.keepOutput(v)
		return
	}
	var typ string
	var structure jsontext.Value
	members := 0
	d.with("outputConfig.textFormat", textFormat, func(member string) {
		members++
		switch member {
		case "type":
			typ = d.str()
		case "structure":
			structure = d.raw()
		}
	})
	if typ != "json_schema" || members != 2 || structure == nil {
		d.keepOutput(v)
		return
	}
	var jsonSchema jsontext.Value
	members = 0
	d.with("outputConfig.textFormat.structure", structure, func(member string) {
		members++
		if member == "jsonSchema" {
			jsonSchema = d.raw()
		}
	})
	if members != 1 || jsonSchema == nil {
		d.keepOutput(v)
		return
	}
	var schema, name jsontext.Value
	members = 0
	d.with("outputConfig.textFormat.structure.jsonSchema", jsonSchema, func(member string) {
		members++
		switch member {
		case "schema":
			schema = d.raw()
		case "name":
			name = d.raw()
		}
	})
	// A name that is null or empty is not written back, and a member the
	// schema shape does not model (description) has no place: either keeps
	// the whole outputConfig as it was.
	if members > 2 || schema == nil || schema.Kind() != '"' || name.Kind() != 0 && (name.Kind() != '"' || len(name) == 2) {
		d.keepOutput(v)
		return
	}
	o := &fantasy.OutputSchema{Schema: jsontext.Value(d.text(d.at, schema))}
	if name.Kind() == '"' {
		o.Name = d.text(d.at, name)
	}
	if len(o.Schema) == 0 {
		d.fail(d.at, "a JSON schema output requires a schema")
		return
	}
	d.req.Output = o
}

// keepOutput leaves an outputConfig this package cannot model whole.
func (d *requestDecoder) keepOutput(v jsontext.Value) {
	if d.err == nil {
		d.topExtra("outputConfig", v)
	}
}

// fields decodes additionalModelRequestFields. The members the client
// derives for the model's family become Request.Reasoning and TopK; the
// rest travel in *Options.AdditionalModelRequestFields.
func (d *requestDecoder) fields(v jsontext.Value) {
	d.with("additionalModelRequestFields", v, func(member string) {
		if d.derived(member) {
			return
		}
		if raw := d.raw(); d.rawOK(d.at, raw) {
			if d.opts.AdditionalModelRequestFields == nil {
				d.opts.AdditionalModelRequestFields = make(map[string]jsontext.Value)
			}
			d.opts.AdditionalModelRequestFields[member] = raw
		}
	})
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
			d.topK(d.at)
			return true
		}
	case familyMistral:
		if member == "top_k" {
			d.topK(d.at)
			return true
		}
	case familyNova, familyNova2:
		if member == "inferenceConfig" {
			d.with(d.at, d.raw(), func(member string) {
				if member != "topK" {
					d.fail(d.at, "additionalModelRequestFields.inferenceConfig member "+member+" cannot be represented: the client writes topK only")
					return
				}
				d.topK(d.at)
			})
			return true
		}
		if familyNova2 == d.fam && member == "reasoningConfig" {
			d.with(d.at, d.raw(), func(member string) {
				switch member {
				case "type":
					if typ := d.str(); typ != "enabled" {
						d.fail(d.at, "unsupported reasoningConfig type "+typ)
					}
				case "maxReasoningEffort":
					if d.null() {
						return // null is an absent effort
					}
					level := d.str()
					if e := decodeEffort(level); effortLevel(e) != level {
						d.fail(d.at, "unsupported maxReasoningEffort "+level)
					} else if d.err == nil {
						d.req.Reasoning = &fantasy.ReasoningConfig{Effort: e}
					}
				default:
					d.fail(d.at, "reasoningConfig member "+member+" cannot be represented")
				}
			})
			return true
		}
	case familyGPTOSS:
		if member == "reasoning_effort" {
			if d.null() {
				return true // null is an absent effort
			}
			level := d.str()
			if e := decodeEffort(level); effortLevel(e) != level {
				d.fail(d.at, "unsupported reasoning_effort "+level)
			} else if d.err == nil {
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
	d.with(d.at, d.raw(), func(member string) {
		switch member {
		case "type":
			typ = d.str()
		case "budget_tokens":
			if !d.null() { // null is an absent budget
				budget, hasBudget = d.integer()
			}
		default:
			d.fail(d.at, "thinking member "+member+" cannot be represented")
		}
	})
	switch typ {
	case "enabled":
		if d.err == nil && (!hasBudget || budget <= 0) {
			d.fail(d.at+".budget_tokens", "enabled thinking requires a positive budget_tokens")
			return
		}
		d.req.Reasoning = &fantasy.ReasoningConfig{Budget: int(budget)}
	case "disabled":
		if d.err == nil && hasBudget {
			d.fail(d.at+".budget_tokens", "disabled thinking takes no budget_tokens")
			return
		}
		d.req.Reasoning = &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}
	default:
		d.fail(d.at+".type", "unsupported thinking type "+typ)
	}
}

// topK reads an integer top_k; null leaves the option unset.
func (d *requestDecoder) topK(where string) {
	if d.null() {
		return
	}
	if n, ok := d.integer(); ok && d.err == nil {
		if n > 1<<31 || n < 0 {
			d.fail(where, "top_k must not be negative")
			return
		}
		d.req.TopK = new(int)
		*d.req.TopK = int(n)
	}
}

// decodeEffort maps a reasoning level to an effort.
func decodeEffort(level string) fantasy.Effort {
	switch level {
	case "low":
		return fantasy.EffortLow
	case "medium":
		return fantasy.EffortMedium
	case "high":
		return fantasy.EffortHigh
	}
	return fantasy.EffortDefault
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
			d.fail(s.name, "Claude with thinking on takes no "+s.name[len("inferenceConfig."):]+" or topP: the API rejects it")
			return
		}
	}
	if !d.hasMaxTokens || d.req.MaxTokens <= rc.Budget {
		d.fail("inferenceConfig.maxTokens", "thinking needs an inferenceConfig.maxTokens above its budget; the client would otherwise invent one")
	}
}
