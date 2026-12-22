package responses

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/reqdec"
	"charm.land/fantasy/v2/internal/servercodec"
)

// Decoded is a decoded request and how its client wants the answer sent,
// which is the server's to act on and never part of the request forwarded.
type Decoded struct {
	Request *fantasy.Request
	// Stream is the stream member: answer with WriteStream when true and
	// WriteResponse otherwise.
	Stream bool
}

// Unmodeled returns the sorted names of the top-level members kept raw in
// the Extra of the request's *Options, nil when there are none: those this
// package does not model, and those it does whose value it could not. They
// are forwarded as the client sent them, and one replaces the modeled member
// of its name.
func (d *Decoded) Unmodeled() []string {
	if o := d.options(); o != nil {
		return servercodec.ExtraKeys(o.Extra)
	}
	return nil
}

// DropUnmodeled deletes the members Unmodeled names, except those in allow,
// so that a client cannot reach past what the gateway checked or rewrote.
// Typed Options and Request fields stay, and built-in tools (web_search, ...)
// are among them: they are in Options.Tools unless the list had to be kept
// raw, so a gateway that forbids them clears that too. Allow "tool_choice"
// only along with "tools". What is nested in the request (ToolSpec.Extra,
// provider parts) is not touched.
func (d *Decoded) DropUnmodeled(allow ...string) {
	if o := d.options(); o != nil {
		servercodec.DropExtra(&o.Extra, allow)
	}
}

// SetModel renames the request to model, the upstream's name for what the
// client asked for. Use it rather than setting Request.Model: reasoning and
// provider blocks in the history replay only to the model that made them, so
// it marks those of the client's model as made by the new one too.
func (d *Decoded) SetModel(model string) {
	if d != nil {
		servercodec.SetModel(d.Request, API, model)
	}
}

// options is the request's own *Options, nil when it has none.
func (d *Decoded) options() *Options {
	if d == nil || d.Request == nil {
		return nil
	}
	o, _ := fantasy.OptionFor[*Options](d.Request)
	return o
}

// DecodeRequest decodes an OpenAI Responses request. stream goes in the
// Decoded result, and stream_options, which only shapes that stream, is
// dropped. Every other top-level member this package does not model,
// metadata included, is retained in the Extra of the request's *Options,
// which only a Responses client reads.
//
// instructions and system or developer message items all become
// Request.System, in order, with instructions first whatever its position in
// the body; the client sends them back as instructions, hoisted ahead of
// input, so their place in the input list is not kept. Other message items
// map to fantasy roles, consecutive assistant items (messages, reasoning,
// function calls) to one assistant message, and each
// function_call_output to a tool result, with its files (which the client
// sends in a user message after it). Reasoning items replay by their
// encrypted_content, with their id and summary text; one that has neither
// encrypted content nor, with store set, an id, cannot replay and is
// rejected. A reasoning item's content reasoning_text (gpt-oss) decodes to
// the same Reasoning.Text and is re-encoded as summary_text: a loss only
// for a server that replays the raw content field. A function_call cut off
// by max_output_tokens (status incomplete) is an Invalid call holding its
// partial arguments.
//
// Members of input items fantasy cannot carry are rejected with
// ErrInvalidRequest naming them, never dropped: an item of any other type
// (web_search_call, item_reference, ...), an unknown member of an item or
// a content part, a refusal, an image or file given by file_id, a
// function_call without call_id or name. Three carry nothing a request
// needs and are left out: an item's status, a message item's id (the API
// assigns ids), and annotations on replayed output text. The id of a
// function_call is kept as ToolCall.ItemID and not replayed; a file sent
// as input_file comes back as the same input_file, with its detail and its
// filename, except that a text file has no such shape on the way out and
// is rejected, and file_data without a filename is rejected (the client
// would name it document.pdf).
//
// A top-level member that appears twice is rejected with ErrInvalidRequest
// naming it: merging would keep both input lists, join both instructions or
// keep both tools lists. A raw value the decoder keeps (a function tool's
// parameters or extra members, a built-in tool object, text.format.schema)
// is rejected too when it repeats a member name, since the encoder refuses
// to write one back out. max_output_tokens and max_tool_calls must be
// positive: zero would be dropped as unset on re-encode.
//
// Function tools fill Request.Tools, and built-in tools (web_search, ...)
// Options.Tools, sent after the function tools; when the wire order
// interleaves them, or function tools disagree on strict (one strict
// switch per request), or the list is empty, the whole raw list stays in
// Extra["tools"], which wins over Request.Tools on encode. tool_choice is
// typed for a mode or a function, and kept raw in Extra["tool_choice"] for
// a built-in tool, or a mode when the request has no tools at all, which
// the client would omit. text.format json_schema is Request.Output; a
// format or text member fantasy cannot model (json_object, a description)
// stays raw in Extra["text"]. reasoning.effort names a level fantasy knows
// or travels in Options.Effort; reasoning.summary is Options.ReasoningSummary.
// Last, NewRequest runs over the result, so what the client cannot send is
// rejected here with its error: everything DecodeRequest accepts re-encodes.
func DecodeRequest(body []byte) (*Decoded, error) {
	d := requestDecoder{req: &fantasy.Request{}, opts: &Options{}}
	if !d.Open(body, API) {
		return nil, invalid("", "request body must be a JSON object")
	}
	if err := jsonr.Object(d.D, &d.S, API, d.member); err != nil {
		d.ReadErr(err)
	}
	d.End()
	d.finish()
	if d.Err != nil {
		return nil, d.Err
	}
	if _, err := NewRequest(d.req, nil); err != nil {
		return nil, err
	}
	return &Decoded{Request: d.req, Stream: d.stream}, nil
}

// requestDecoder reads the body with the shared request-decoder kit.
type requestDecoder struct {
	reqdec.Decoder
	req  *fantasy.Request
	opts *Options
	// stream is the stream member.
	stream bool
	// instructions is the instructions member, held until finish so it
	// leads System whatever its position in the body.
	instructions string
	// items counts the input items that mapped to something, so an empty
	// input is told from one holding only unrepresentable items.
	items int
	// rawTools is the wire tools array. toolsRaw marks a list that has to
	// go back whole: function tools that disagree on strict, built-in
	// tools ahead of function ones (the client sends built-ins last), or
	// an empty list, which the client would omit.
	rawTools jsontext.Value
	toolsRaw bool
	// anyBuiltin marks a built-in tool seen among function tools.
	anyBuiltin bool
	// Function tool strict is uniform: see chatcompletions.DecodeRequest.
	strict reqdec.StrictState
	// tool_choice is kept raw for a built-in tool, or a mode in a request
	// without tools, which the client would omit.
	rawToolChoice jsontext.Value
	hasToolChoice bool
	// toolChoiceRaw marks a tool_choice for a built-in tool, which fantasy
	// cannot name; a mode is also kept raw in a request without tools,
	// which the client would omit.
	toolChoiceRaw   bool
	toolChoiceNamed bool
}

// finish applies the rules that depend on the whole body.
func (d *requestDecoder) finish() {
	if d.Err != nil {
		return
	}
	// instructions leads System whatever its position in the body, so the
	// re-encoded instructions string does not depend on member order.
	if d.instructions != "" {
		d.req.System = append([]fantasy.Part{fantasy.TextPart(d.instructions)}, d.req.System...)
	}
	if d.req.Model == "" {
		d.Fail("model", "model must not be empty")
		return
	}
	if d.items == 0 {
		d.Fail("input", "input must not be empty")
		return
	}
	// System and developer messages become instructions; a request holding
	// nothing else would go back out with an empty input, which the API
	// refuses.
	if len(d.req.Messages) == 0 {
		d.Fail("input", "input must hold at least one message that is not a system or developer message")
		return
	}
	if v, ok := d.strict.Last(); ok {
		d.opts.StrictTools = v
	}
	if d.toolsRaw {
		d.Extra("tools", d.rawTools, &d.opts.Extra)
	}
	if d.hasToolChoice && (d.toolChoiceRaw || !d.toolChoiceNamed && len(d.req.Tools) == 0 && len(d.opts.Tools) == 0) {
		d.Extra("tool_choice", d.rawToolChoice, &d.opts.Extra)
	}
	d.req.Options = []fantasy.Option{d.opts}
}

func (d *requestDecoder) member(name []byte) error {
	d.At = string(name)
	if d.Names.Seen(d.At) {
		d.Err = d.RepeatedName(d.At, d.At)
		return d.Err
	}
	switch d.At {
	case "model":
		if d.req.Model = d.Str(); d.Err == nil && d.req.Model == "" {
			d.Fail("model", "model must not be empty")
		}
	case "input":
		d.input()
	case "instructions":
		d.instructions = d.Str()
	case "tools":
		d.rawTools = d.Raw()
		d.tools(d.rawTools)
	case "tool_choice":
		d.toolChoice(d.Raw())
	case "max_output_tokens":
		if v := d.Integer("max_output_tokens"); v != nil {
			if *v <= 0 {
				d.Fail("max_output_tokens", "max_output_tokens must be a positive integer")
			}
			d.req.MaxTokens = int(*v)
		}
	case "temperature":
		if v := d.Number("temperature", false); v != nil {
			if *v < 0 || *v > 2 {
				d.Fail("temperature", "temperature must be between 0 and 2")
			}
			d.req.Temperature = v
		}
	case "top_p":
		if v := d.Number("top_p", false); v != nil {
			if *v < 0 || *v > 1 {
				d.Fail("top_p", "top_p must be between 0 and 1")
			}
			d.req.TopP = v
		}
	case "stream":
		if v := d.Boolean("stream"); v != nil {
			d.stream = *v
		}
	case "stream_options":
		if v := d.Raw(); v.Kind() != '{' && v.Kind() != 'n' && d.Err == nil {
			d.Fail("stream_options", "stream_options must be an object or null")
		}
	case "reasoning":
		d.reasoning(d.Raw())
	case "text":
		d.text(d.Raw())
	case "include":
		d.include(d.Raw())
	case "parallel_tool_calls":
		d.req.ParallelToolCalls = d.Boolean("parallel_tool_calls")
	case "store":
		d.opts.Store = d.Boolean("store")
	case "previous_response_id":
		d.opts.PreviousResponseID = d.Str()
	case "max_tool_calls":
		if v := d.Integer("max_tool_calls"); v != nil {
			if *v <= 0 {
				d.Fail("max_tool_calls", "max_tool_calls must be a positive integer")
			}
			d.opts.MaxToolCalls = int(*v)
		}
	case "user":
		d.opts.User = d.Str()
	case "safety_identifier":
		d.opts.SafetyIdentifier = d.Str()
	case "prompt_cache_key":
		d.opts.PromptCacheKey = d.Str()
	case "service_tier":
		d.opts.ServiceTier = d.Str()
	case "metadata":
		if v := d.Raw(); v.Kind() == '{' {
			d.Extra("metadata", v, &d.opts.Extra)
		} else if v.Kind() != 'n' && d.Err == nil {
			d.Fail("metadata", "metadata must be an object or null")
		}
	default:
		// A member with an empty name has no meaning to pass through, and
		// as an Extra key it would collide with itself on re-encode.
		if len(name) == 0 {
			d.Fail("", "a member has an empty name")
			return d.D.SkipValue()
		}
		d.ExtraMember(name, &d.opts.Extra)
	}
	if d.Err != nil {
		return d.Err // never a typed nil *fantasy.Error: that is a non-nil error
	}
	return nil
}

// tools maps the tools array: function tools to Request.Tools and
// built-in tools to Options.Tools, or keeps the list whole (see
// requestDecoder.toolsRaw).
func (d *requestDecoder) tools(v jsontext.Value) {
	switch v.Kind() {
	case 'n':
		return
	case '[':
	default:
		d.Fail("tools", "tools must be an array or null")
		return
	}
	n := 0
	d.List("tools", v, func(where string, e jsontext.Value) {
		n++
		members := map[string]jsontext.Value{}
		// Every member's raw value is kept (a function tool's parameters or
		// extra, a built-in tool's settings), and the encoder refuses a value
		// that repeats a member name.
		d.With(where, e, func(name string) {
			raw := d.Raw()
			if d.Err == nil && jsonr.HasDuplicateNames(raw) {
				d.Fail(where+"."+name, "a value repeats an object member name, which cannot be passed through")
			}
			members[name] = raw
		}, true)
		if d.Err != nil {
			return
		}
		typ := reqdec.Unquote(members["type"])
		if typ != "" && typ != "function" {
			d.opts.Tools = append(d.opts.Tools, Tool{Type: typ, Extra: members})
			d.anyBuiltin = true
			return
		}
		if d.anyBuiltin {
			d.toolsRaw = true // the client sends built-in tools after function tools
		}
		spec := fantasy.ToolSpec{Name: reqdec.Unquote(members["name"]), Description: reqdec.Unquote(members["description"])}
		if spec.Name == "" {
			d.Fail(where+".name", "function tool requires a name")
			return
		}
		for name, raw := range members {
			switch name {
			case "name", "description", "type":
			case "parameters":
				if raw.Kind() == 'n' {
					continue
				}
				if raw.Kind() != '{' {
					d.Fail(where+".parameters", "parameters must be an object or null")
					return
				}
				spec.Schema = raw
			case "strict":
				state, ok := reqdec.StrictOf(raw)
				if !ok {
					d.Fail(where+".strict", "strict must be a boolean or null")
					return
				}
				d.strict.Observe(state)
				if d.strict.Mixed {
					d.toolsRaw = true
				}
			default:
				if spec.Extra == nil {
					spec.Extra = make(map[string]jsontext.Value)
				}
				spec.Extra[name] = raw
			}
		}
		d.req.Tools = append(d.req.Tools, spec)
	})
	if n == 0 {
		d.toolsRaw = true
	}
}

// toolChoice maps tool_choice: a mode, a function by name, or a built-in
// tool, which stays raw.
func (d *requestDecoder) toolChoice(v jsontext.Value) {
	d.hasToolChoice = true
	d.rawToolChoice = v
	switch v.Kind() {
	case 'n':
		d.hasToolChoice = false
	case '"':
		switch mode := reqdec.Unquote(v); mode {
		case "auto", "none", "required":
			d.req.ToolChoice.Mode = map[string]fantasy.ToolChoiceMode{"auto": fantasy.ToolAuto, "none": fantasy.ToolNone, "required": fantasy.ToolRequired}[mode]
		default:
			d.Fail("tool_choice", "unknown tool_choice "+mode)
		}
	case '{':
		var typ, name string
		d.With("tool_choice", v, func(member string) {
			switch member {
			case "type":
				typ = d.Str()
			case "name":
				name = d.Str()
			default:
				d.Fail("tool_choice."+member, "unknown tool_choice member")
			}
		}, true)
		if d.Err != nil {
			return
		}
		switch typ {
		case "function":
			if name == "" {
				d.Fail("tool_choice.name", "named tool_choice requires name")
				return
			}
			d.req.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: name}
			d.toolChoiceNamed = true
		case "":
			d.Fail("tool_choice", "tool_choice requires a type")
		default:
			d.toolChoiceRaw = true
		}
	default:
		d.Fail("tool_choice", "tool_choice must be a string, an object, or null")
	}
}

// reasoning maps reasoning.effort and reasoning.summary.
func (d *requestDecoder) reasoning(v jsontext.Value) {
	if v.Kind() == 'n' {
		return
	}
	d.With("reasoning", v, func(name string) {
		raw := d.Raw()
		switch name {
		case "effort":
			switch raw.Kind() {
			case 'n':
			case '"':
				d.effort(reqdec.Unquote(raw))
			default:
				d.Fail("reasoning.effort", "effort must be a string or null")
			}
		case "summary":
			switch raw.Kind() {
			case 'n':
			case '"':
				switch s := reqdec.Unquote(raw); s {
				case "auto", "concise", "detailed", "none", "":
					d.opts.ReasoningSummary = s
				default:
					d.Fail("reasoning.summary", "unknown reasoning summary "+s)
				}
			default:
				d.Fail("reasoning.summary", "summary must be a string or null")
			}
		default:
			d.Fail("reasoning."+name, "reasoning member "+name+" cannot be represented")
		}
	}, true)
	// A summary without an effort still turns reasoning on; the client
	// then asks for the encrypted content stateless replay needs.
	if d.Err == nil && d.req.Reasoning == nil && d.opts.Effort == "" && d.opts.ReasoningSummary != "" && d.opts.ReasoningSummary != "none" {
		d.req.Reasoning = &fantasy.ReasoningConfig{}
	}
}

// effort maps a level fantasy names, or keeps one it does not in Options.
func (d *requestDecoder) effort(level string) {
	if e, ok := reqdec.ParseEffort(level); ok {
		d.req.Reasoning = &fantasy.ReasoningConfig{Effort: e}
		return
	}
	d.opts.Effort = level
}

// text maps text.format json_schema to Request.Output and text.verbosity
// to Options.Verbosity; a text member fantasy cannot model keeps the whole
// object raw in Extra["text"].
func (d *requestDecoder) text(v jsontext.Value) {
	raw := false
	if v.Kind() != 'n' {
		d.With("text", v, func(name string) {
			switch name {
			case "verbosity":
				d.opts.Verbosity = d.Str()
			case "format":
				if !d.format(d.Raw()) {
					raw = true
				}
			default:
				d.Raw()
				raw = true
			}
		}, true)
	}
	if raw && d.Err == nil {
		d.Extra("text", v, &d.opts.Extra)
	}
}

// format reads text.format; it reports whether fantasy models it. A JSON
// schema without a name or with a description has no faithful carrier.
func (d *requestDecoder) format(v jsontext.Value) bool {
	var out fantasy.OutputSchema
	var strict *bool
	typ, ok := "", true
	if v.Kind() != 'n' {
		d.With("text.format", v, func(name string) {
			switch name {
			case "type":
				typ = d.Str()
			case "name":
				out.Name = d.Str()
			case "description":
				d.Raw()
				ok = false
			case "schema":
				s := d.Raw()
				if s.Kind() != '{' && d.Err == nil {
					d.Fail("text.format.schema", "schema must be an object")
				}
				if d.Err == nil && jsonr.HasDuplicateNames(s) {
					d.Fail("text.format.schema", "a value repeats an object member name, which cannot be passed through")
				}
				out.Schema = s
			case "strict":
				strict = d.Boolean("text.format.strict")
			default:
				d.Raw()
				ok = false
			}
		}, true)
	}
	if typ != "json_schema" {
		// "text" (or no format) is the default and asks for nothing, but
		// only when it carries nothing else. json_object and any other
		// format type have no fantasy carrier, so the whole text object
		// stays raw rather than being dropped.
		return ok && (typ == "" || typ == "text") && out.Name == "" && len(out.Schema) == 0 && strict == nil
	}
	if out.Name == "" || len(out.Schema) == 0 {
		return false
	}
	d.req.Output = &out
	d.opts.StrictOutput = strict
	// A description (or other member) fantasy cannot carry keeps the whole
	// text object raw as well, so the wire loses nothing; Output still
	// serves fantasy consumers. Raw wins on encode.
	return ok
}

// include maps the include list; an empty one is kept raw, since the
// client would omit it.
func (d *requestDecoder) include(v jsontext.Value) {
	if v.Kind() == 'n' {
		return
	}
	n := 0
	d.List("include", v, func(where string, e jsontext.Value) {
		if e.Kind() != '"' {
			d.Fail(where, "include values must be strings")
			return
		}
		d.opts.Include = append(d.opts.Include, reqdec.Unquote(e))
		n++
	})
	if n == 0 && d.Err == nil {
		d.Extra("include", v, &d.opts.Extra)
	}
}
