package generatecontent

import (
	"encoding/json/jsontext"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/reqdec"
)

// readTools maps tools: function declarations to Request.Tools and
// built-in tools to Options.Tools, in wire order; a list of another shape
// stays whole in Extra (see DecodeRequest).
func (d *requestDecoder) readTools(v jsontext.Value) {
	d.req.Tools = d.req.Tools[:0]
	d.opts.Tools = nil
	d.toolsRaw, d.builtinSeen, d.functionTools = false, false, 0
	if v.Kind() == 'n' {
		return
	}
	if v.Kind() != '[' {
		d.Fail("tools", "tools must be an array or null")
		return
	}
	n := 0
	d.List("tools", v, func(where string, e jsontext.Value) {
		n++
		var decls jsontext.Value
		haveDecls := false
		var extra map[string]jsontext.Value
		d.With(where, e, func(name string) {
			r := d.Raw()
			if name == "functionDeclarations" {
				if r.Kind() != 'n' {
					decls, haveDecls = r, true
				}
				return
			}
			if !d.RawOK(d.At, r) {
				return
			}
			if extra == nil {
				extra = map[string]jsontext.Value{}
			}
			extra[name] = r
		}, true)
		if d.Err != nil {
			return
		}
		if !haveDecls {
			d.builtinSeen = true
			d.opts.Tools = append(d.opts.Tools, Tool{Extra: extra})
			return
		}
		d.functionTools++
		if d.builtinSeen || len(extra) > 0 || d.functionTools > 1 {
			d.toolsRaw = true // not one tool of function declarations, then built-ins
		}
		if decls.Kind() != '[' {
			d.Fail(where+".functionDeclarations", "functionDeclarations must be an array")
			return
		}
		d.List(where+".functionDeclarations", decls, func(dw string, decl jsontext.Value) { d.declaration(dw, decl) })
	})
	if d.Err == nil && n == 0 {
		d.toolsRaw = true // the client would omit an empty list
	}
}

// declaration maps one function declaration.
func (d *requestDecoder) declaration(where string, v jsontext.Value) {
	var spec fantasy.ToolSpec
	var legacy, schema jsontext.Value
	haveLegacy, haveSchema := false, false
	d.With(where, v, func(name string) {
		switch name {
		case "name":
			spec.Name = d.Str()
		case "description":
			spec.Description = d.Str()
		case "parameters":
			if r := d.Raw(); r.Kind() != 'n' {
				legacy, haveLegacy = r, true
			}
		case "parametersJsonSchema":
			if r := d.Raw(); r.Kind() != 'n' {
				schema, haveSchema = r, true
			}
		default:
			r := d.Raw()
			if r.Kind() != 'n' {
				if !d.RawOK(d.At, r) {
					return
				}
				if spec.Extra == nil {
					spec.Extra = map[string]jsontext.Value{}
				}
				spec.Extra[name] = r
			}
		}
	}, true)
	if d.Err != nil {
		return
	}
	if spec.Name == "" {
		d.Fail(where+".name", "a function declaration requires a name")
		return
	}
	switch {
	case haveLegacy && haveSchema:
		d.Fail(where, "a function declaration holds parameters or parametersJsonSchema, not both")
		return
	case haveLegacy:
		if spec.Schema = d.legacySchema(where+".parameters", legacy); d.Err != nil {
			return
		}
	case haveSchema:
		if schema.Kind() != '{' {
			d.Fail(where+".parametersJsonSchema", "parametersJsonSchema must be an object")
			return
		}
		if !d.RawOK(where+".parametersJsonSchema", schema) {
			return
		}
		spec.Schema = schema
	}
	d.req.Tools = append(d.req.Tools, spec)
}

// legacySchema turns a schema in the API's own spelling (parameters,
// responseSchema) into the JSON Schema the client sends: type names in
// lowercase, nullable: true as "null" among the types. Every other
// keyword passes as it is. A keyword JSON Schema cannot carry (a type
// JSON Schema does not name, exclusiveMinimum or exclusiveMaximum as a
// boolean) is refused.
func (d *requestDecoder) legacySchema(where string, v jsontext.Value) jsontext.Value {
	// The keywords pass through as they are; a repeated one could not.
	if !d.RawOK(where, v) {
		return nil
	}
	var e jsonw.Enc
	d.legacyWrite(where, v, &e)
	if d.Err != nil {
		return nil
	}
	return e.B
}

// legacyWrite appends v as JSON Schema.
func (d *requestDecoder) legacyWrite(where string, v jsontext.Value, e *jsonw.Enc) {
	switch v.Kind() {
	case '{':
		members := d.members(where, v)
		nullable := false
		for _, kv := range members {
			if kv.name != "nullable" {
				continue
			}
			switch kv.value.Kind() {
			case 't':
				nullable = true
			case 'f', 'n':
			default:
				d.Fail(where+".nullable", "nullable must be a boolean")
			}
		}
		o := e.Object(nil)
		typed := false
		for _, kv := range members {
			switch kv.name {
			case "nullable":
				continue
			case "type":
				typed = true
				o.Key("type")
				d.legacyType(where+".type", kv.value, nullable, e)
				continue
			case "exclusiveMinimum", "exclusiveMaximum":
				if k := kv.value.Kind(); k == 't' || k == 'f' {
					d.Fail(where+"."+kv.name, "a boolean "+kv.name+" is not JSON Schema; give the number")
					continue
				}
			}
			o.Key(kv.name)
			d.legacyWrite(where+"."+kv.name, kv.value, e)
		}
		if nullable && !typed {
			d.Fail(where+".nullable", "nullable without a type has no JSON Schema spelling")
		}
		o.End()
	case '[':
		e.B = append(e.B, '[')
		d.List(where, v, func(iw string, item jsontext.Value) {
			if e.B[len(e.B)-1] != '[' {
				e.B = append(e.B, ',')
			}
			d.legacyWrite(iw, item, e)
		})
		e.B = append(e.B, ']')
	default:
		e.Raw(v)
	}
}

// member is one member of a schema object.
type member struct {
	name  string
	value jsontext.Value
}

// members lists the name and value of each member of the object v, in
// order, as copies.
func (d *requestDecoder) members(where string, v jsontext.Value) []member {
	var out []member
	dec := reqdec.Sub(v)
	var names []byte
	if err := jsonr.Object(dec, &names, API, func(name []byte) error {
		n := string(name) // name is invalid after the next read
		value, err := jsonr.Raw(dec)
		out = append(out, member{name: n, value: value})
		return err
	}); err != nil {
		d.ReadErr(err)
	}
	return out
}

// legacyType writes a type name in JSON Schema's spelling, with null
// added for a nullable value.
func (d *requestDecoder) legacyType(where string, v jsontext.Value, nullable bool, e *jsonw.Enc) {
	s := reqdec.Unquote(v)
	if s == "" {
		d.Fail(where, "type must be a string")
		return
	}
	lower := strings.ToLower(s)
	switch lower {
	case "string", "number", "integer", "boolean", "array", "object", "null":
	default:
		d.Fail(where, "type "+s+" is not one JSON Schema names")
		return
	}
	if !nullable {
		e.Str(lower)
		return
	}
	if lower == "null" {
		e.Str("null")
		return
	}
	e.B = append(e.B, '[')
	e.Str(lower)
	e.B = append(e.B, ',')
	e.Str("null")
	e.B = append(e.B, ']')
}

// readToolConfig maps toolConfig.functionCallingConfig to Request.ToolChoice;
// what fantasy cannot name keeps toolConfig raw.
func (d *requestDecoder) readToolConfig(v jsontext.Value) {
	d.toolConfigRaw = false
	if v.Kind() == 'n' {
		return
	}
	if v.Kind() != '{' {
		d.Fail("toolConfig", "toolConfig must be an object or null")
		return
	}
	var fcc jsontext.Value
	haveFCC := false
	d.With("toolConfig", v, func(name string) {
		if name != "functionCallingConfig" {
			if r := d.Raw(); r.Kind() != 'n' {
				d.toolConfigRaw = true
			}
			return
		}
		if r := d.Raw(); r.Kind() != 'n' {
			fcc, haveFCC = r, true
		}
	}, true)
	if d.Err != nil || !haveFCC || d.toolConfigRaw {
		return
	}
	if fcc.Kind() != '{' {
		d.Fail("toolConfig.functionCallingConfig", "functionCallingConfig must be an object")
		return
	}
	var mode string
	var names []string
	seenMode := false
	d.With("toolConfig.functionCallingConfig", fcc, func(name string) {
		switch name {
		case "mode":
			mode, seenMode = d.Str(), true
		case "allowedFunctionNames":
			r := d.Raw()
			if r.Kind() == 'n' {
				return
			}
			d.List(d.At, r, func(nw string, n jsontext.Value) {
				if n.Kind() != '"' {
					d.Fail(nw, "allowed function names must be strings")
					return
				}
				names = append(names, reqdec.Unquote(n))
			})
		default:
			if r := d.Raw(); r.Kind() != 'n' {
				d.toolConfigRaw = true
			}
		}
	}, true)
	if d.Err != nil || d.toolConfigRaw {
		return
	}
	if !seenMode {
		d.toolConfigRaw = true
		return
	}
	switch mode {
	case ModeNone:
		if len(names) == 0 {
			d.req.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNone}
			return
		}
	case ModeAny:
		switch len(names) {
		case 0:
			d.req.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolRequired}
			return
		case 1:
			d.req.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: names[0]}
			return
		}
	case ModeAuto:
		if len(names) == 0 {
			return // the default, which sends nothing
		}
	}
	d.toolConfigRaw = true
}
