package generatecontent

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// generationConfig maps generationConfig; raw keeps the whole member when
// a part of it has no model-independent encoding (see DecodeRequest).
func (d *requestDecoder) generationConfig(v jsontext.Value) {
	d.generationRaw = false
	if v.Kind() == 'n' {
		return
	}
	if v.Kind() != '{' {
		d.fail("generationConfig", "generationConfig must be an object or null")
		return
	}
	var mime string
	var schema, legacy jsontext.Value
	haveSchema, haveLegacy := false, false
	// keepRaw marks a member fantasy cannot model.
	keepRaw := func() { d.generationRaw = true }
	d.with("generationConfig", v, func(name string) {
		switch name {
		case "maxOutputTokens":
			if n, ok := d.integer(d.at); ok {
				if n < 1 {
					d.fail(d.at, "maxOutputTokens must be at least 1")
					return
				}
				d.req.MaxTokens = int(n)
			}
		case "temperature":
			if f, ok := d.number(d.at); ok {
				if f < 0 || f > 2 {
					d.fail(d.at, "temperature must be between 0 and 2")
					return
				}
				d.req.Temperature = &f
			}
		case "topP":
			if f, ok := d.number(d.at); ok {
				if f < 0 || f > 1 {
					d.fail(d.at, "topP must be between 0 and 1")
					return
				}
				d.req.TopP = &f
			}
		case "stopSequences":
			r := d.raw()
			if r.Kind() == 'n' {
				return
			}
			if r.Kind() != '[' {
				d.fail(d.at, "stopSequences must be an array")
				return
			}
			d.list(d.at, r, func(sw string, s jsontext.Value) {
				if s.Kind() != '"' {
					d.fail(sw, "stop sequences must be strings")
					return
				}
				if text := unquote(s); text != "" {
					d.req.Stop = append(d.req.Stop, text)
				} else {
					d.fail(sw, "a stop sequence must not be empty")
				}
			})
		case "candidateCount":
			if n, ok := d.integer(d.at); ok {
				switch {
				case n < 1:
					d.fail(d.at, "candidateCount must be at least 1")
				case n > 1:
					d.fail(d.at, "candidateCount above 1 cannot be answered: fantasy reports the first candidate")
				}
			}
		case "topK":
			if n, ok := d.integer(d.at); ok {
				if n < 1 {
					d.fail(d.at, "topK must be at least 1")
					return
				}
				topK := int(n)
				d.req.TopK = &topK
			}
		case "responseMimeType":
			mime = d.str()
		case "responseJsonSchema":
			if r := d.raw(); r.Kind() != 'n' {
				if r.Kind() != '{' {
					d.fail(d.at, "responseJsonSchema must be an object")
					return
				}
				if jsonr.HasDuplicateNames(r) {
					d.err = repeatedNames(d.at)
					return
				}
				schema, haveSchema = r, true
			}
		case "responseSchema":
			if r := d.raw(); r.Kind() != 'n' {
				legacy, haveLegacy = r, true
			}
		case "thinkingConfig":
			if r := d.raw(); r.Kind() != 'n' && !d.thinkingConfig(r) {
				d.generationRaw = true
			}
		default:
			if r := d.raw(); r.Kind() != 'n' {
				keepRaw()
			}
		}
	})
	if d.err != nil {
		return
	}
	switch {
	case haveLegacy && haveSchema:
		d.fail("generationConfig", "generationConfig holds responseSchema or responseJsonSchema, not both")
		return
	case haveLegacy:
		if schema = d.legacySchema("generationConfig.responseSchema", legacy); d.err != nil {
			return
		}
		haveSchema = true
	}
	// A schema is applied only to a JSON reply, and JSON is requested only
	// by a schema: either without the other depends on how the API reads it.
	if haveSchema || mime == "application/json" {
		if !haveSchema || mime != "application/json" {
			d.generationRaw = true
		} else {
			d.req.Output = &fantasy.OutputSchema{Schema: schema}
		}
	} else if mime != "" && mime != "text/plain" {
		d.generationRaw = true
	}
}

// thinkingConfig maps thinkingConfig, where its encoding does not depend
// on the model family. It reports whether it could; otherwise the caller
// keeps generationConfig raw.
func (d *requestDecoder) thinkingConfig(v jsontext.Value) bool {
	if v.Kind() != '{' {
		d.fail(d.at, "thinkingConfig must be an object or null")
		return false
	}
	var level string
	var budget *int64
	include := false
	ok := true
	d.with(d.at, v, func(name string) {
		switch name {
		case "thinkingLevel":
			level = d.str()
		case "thinkingBudget":
			if n, ok := d.integer(d.at); ok {
				budget = &n
			}
		case "includeThoughts":
			var valid bool
			include, valid = d.boolean(d.at)
			ok = ok && valid
		default:
			if r := d.raw(); r.Kind() != 'n' {
				ok = false
			}
		}
	})
	if d.err != nil {
		return false
	}
	if !ok || level != "" && budget != nil {
		return false // NewRequest refuses level and budget together, as the API does
	}
	switch {
	case budget != nil:
		if *budget < -1 {
			d.fail("generationConfig.thinkingConfig.thinkingBudget", "thinkingBudget must be -1 or a number of tokens")
			return false
		}
		b := int(*budget)
		d.opts.ThinkingBudget = &b
		if include && b == 0 {
			return false // thoughts cannot be included with thinking off
		}
	case level != "":
		d.opts.ThinkingLevel = level
	case !include:
		return true // {} or includeThoughts false: nothing is asked
	default:
		// includeThoughts alone: what NewRequest derives for it depends on
		// the model family, and the body names no model.
		return false
	}
	if include {
		d.req.Reasoning = &fantasy.ReasoningConfig{}
	}
	return true
}
