package messages

import (
	"encoding/json/jsontext"
	"strconv"
	"strings"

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
// Typed Options and Request fields stay, so a request whose raw "tools" is
// dropped loses its server tools (web_search_...) and still sends the client
// tools in Request.Tools; allow "tool_choice" only along with "tools", and
// reset Request.ToolChoice when no tool is left for it to force. What is
// nested in the request (ToolSpec.Extra, provider parts) is not touched.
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

// DecodeRequest decodes an Anthropic Messages request. stream goes in the
// Decoded result. Every other top-level member this package does not model
// is retained in the Extra of the request's *Options, which only a Messages
// client reads; unknown members of a client tool travel in ToolSpec.Extra.
//
// Content is read by the package's own wire decoder, then mapped: system
// is hoisted to Request.System; user and assistant messages map to fantasy
// roles, and each tool_result block to a tool result part inside the user
// message that carries it, which is how the client sends it back.
// cache_control becomes a cache hint on the part or tool it marks. A
// content block the wire decoder refuses is reported at its index, with a
// snippet of the block, since its error names neither.
// thinking and redacted_thinking blocks become reasoning with its
// signature or encrypted data, which replays to this API; a thinking block
// without a signature cannot replay and is rejected, as the API rejects it.
// A block of a type this package does not model (server tool use and
// results) becomes a provider part holding the block verbatim, from an
// assistant message only: the client converter drops provider blocks
// anywhere else, such as a web_search_tool_result inside a tool_result, so
// those are rejected rather than forwarded without them.
//
// A member fantasy cannot carry is rejected with ErrInvalidRequest naming
// it, never dropped: an unknown member of a message, a content block or a
// source; a member that belongs to a block of another type (is_error on a
// text block, a title on a tool_use, a document with both a source and text
// content); a document context; a tool_use whose input is not an object; a
// tool_choice or thinking type this package cannot name; a sampler other
// than the API default with thinking on, which the API rejects. Two
// members carry nothing a request needs and are left out: citations on a
// text block, which are output, and empty text blocks, which the API
// rejects. A JSON null is an absent member, wherever the member is optional.
// A top-level member that appears twice is rejected, not merged: two
// messages arrays must not become one turn twice and two system prompts
// must not be joined. Where a null once unset an earlier value, a second
// occurrence (null included) is refused too.
//
// An image or document fetched by url has no media type on the wire. It
// becomes a file of type image/* or application/pdf, the only kinds the API
// fetches, and each maps back to its block. A base64 source's media type
// decides the block too, not the block's own type: an image block carrying
// a PDF is sent back as a document, and a document carrying plain text as a
// text source. Tools are client tools (type absent or custom, which mean the
// same, so custom is not sent back) and need input_schema. A list that holds a server tool (web_search_...) is kept
// whole in Extra["tools"], since fantasy cannot model it faithfully;
// Extra["tools"] wins over Request.Tools on encode, so edit it there.
//
// thinking sets Request.Reasoning: enabled with its budget, disabled as
// EffortNone, adaptive through *Options, where output_config.effort gives
// the effort. metadata.user_id is Options.User; a metadata with any other
// member stays whole in Extra["metadata"], as does an output_config this
// package cannot model (an effort without adaptive thinking, a format that
// is not a JSON schema). Every member of both is read, so one that is not
// a string is no error. tool_choice maps to fantasy.ToolChoice, and
// disable_parallel_tool_use true to *Options.
//
// Last, NewRequest runs over the result: what the converter cannot send,
// such as forced tool choice with thinking on or a budget above max_tokens,
// is rejected here with the converter's own error. Everything DecodeRequest
// accepts therefore re-encodes.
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
	// hasMaxTokens tells an absent max_tokens from a zero one.
	hasMaxTokens bool
	// rawTools is the wire tools array; foreignTools marks a tool that is
	// not a client tool, which keeps the whole list in Extra.
	rawTools     jsontext.Value
	foreignTools bool
	// tool_choice and output_config are decoded once the body is read, as
	// each depends on members that may follow it.
	rawToolChoice   jsontext.Value
	rawOutputConfig jsontext.Value
}

func (d *requestDecoder) member(name []byte) error {
	n := string(name)
	d.At = n
	if d.Names.Seen(n) {
		// Merging would keep both messages arrays, join both system prompts
		// or keep the last of two tool_choice values, null included.
		d.Err = invalid(n, "member "+n+" appears twice")
		return d.Err
	}
	switch n {
	case "model":
		d.req.Model = d.StrRequired()
	case "max_tokens":
		d.hasMaxTokens = true
		v, err := jsonr.Int(d.D, API)
		d.ReadErr(err)
		d.req.MaxTokens = int(v)
	case "system", "messages":
		if n == "messages" && d.D.PeekKind() != '[' {
			d.Fail("messages", "messages must be an array")
			break
		}
		c := d.blocks(n)
		d.At = n
		if n == "system" {
			d.system(c)
		} else {
			d.messages(c)
		}
	case "tools":
		// null is an absent member.
		if v := d.Raw(); v.Kind() != 'n' {
			d.rawTools = v
			d.tools(v)
		}
	case "tool_choice":
		// null is an absent member.
		if v := d.Raw(); v.Kind() == '{' {
			d.rawToolChoice = v
		} else if v.Kind() != 0 && v.Kind() != 'n' {
			d.Fail("tool_choice", "tool_choice must be an object or null")
		}
	case "temperature":
		d.req.Temperature = d.Number("temperature", false)
	case "top_p":
		d.req.TopP = d.Number("top_p", false)
	case "top_k":
		if v := d.Number("top_k", true); v != nil {
			d.req.TopK = new(int)
			*d.req.TopK = int(*v)
		}
	case "stop_sequences":
		if v := d.Raw(); v.Kind() != 'n' {
			d.List("stop_sequences", v, func(where string, v jsontext.Value) {
				if s := d.Text(where, v); s != "" {
					d.req.Stop = append(d.req.Stop, s)
				} else {
					d.Fail(where, "a stop sequence must be a non-empty string")
				}
			})
		}
	case "thinking":
		if v := d.Raw(); v.Kind() != 'n' {
			d.thinking(v)
		}
	case "output_config":
		if v := d.Raw(); v.Kind() != 'n' {
			d.rawOutputConfig = v
		}
	case "metadata":
		if v := d.Raw(); v.Kind() != 'n' {
			d.metadata(v)
		}
	case "stream":
		if v := d.Boolean("stream"); v != nil {
			d.stream = *v
		}
	default:
		d.ExtraMember(name, &d.opts.Extra)
	}
	if d.Err != nil {
		return d.Err // never a typed nil *fantasy.Error: that is a non-nil error
	}
	return nil
}

// messages maps each turn. The wire decoder treats a message as a block of
// unknown type and keeps it whole in Raw, so each is walked from there.
func (d *requestDecoder) messages(c Content) {
	for i := range c {
		where := "messages[" + strconv.Itoa(i) + "]"
		var role fantasy.Role
		var content Content
		d.With(where, c[i].Raw, func(name string) {
			switch name {
			case "role":
				switch r := d.StrRequired(); r {
				case "user":
					role = fantasy.RoleUser
				case "assistant":
					role = fantasy.RoleAssistant
				default:
					d.Fail(d.At, "unknown message role "+r)
				}
			case "content":
				content = d.blocks(d.At)
			default:
				d.Fail(d.At, "message member "+name+" cannot be represented")
			}
		}, false)
		if d.Err != nil {
			return
		}
		parts := d.parts(where+".content", role, content)
		if role == 0 || len(parts) == 0 {
			d.Fail(where+".content", "message requires a role and non-empty content")
			return
		}
		d.req.Messages = append(d.req.Messages, fantasy.Message{Role: role, Parts: parts})
	}
}

// metadata keeps a lone user id in Options.User; anything else stays whole
// in Extra. Every member is read, whatever its type: one kept whole is not
// decoded.
func (d *requestDecoder) metadata(v jsontext.Value) {
	var user string
	members := 0
	d.With("metadata", v, func(name string) {
		members++
		if name == "user_id" {
			user = d.StrRequired()
		} else {
			d.Raw()
		}
	}, false)
	if d.Err != nil {
		return
	}
	if members == 1 && user != "" {
		d.opts.User = user
	} else {
		d.Extra("metadata", v, &d.opts.Extra)
	}
}

func (d *requestDecoder) thinking(v jsontext.Value) {
	var typ, display string
	var budget int64
	hasBudget := false
	d.With("thinking", v, func(name string) {
		switch name {
		case "type":
			typ = d.StrRequired()
		case "display":
			display = d.StrRequired()
		case "budget_tokens":
			var err error
			budget, err = jsonr.Int(d.D, API)
			d.ReadErr(err)
			hasBudget = true
		default:
			d.Fail(d.At, "thinking member "+name+" cannot be represented")
		}
	}, false)
	if display != "" {
		d.opts.ThinkingDisplay = display
	}
	switch typ {
	case "enabled":
		if !hasBudget || budget <= 0 {
			d.Fail("thinking.budget_tokens", "enabled thinking requires a positive budget_tokens")
			return
		}
		d.req.Reasoning = &fantasy.ReasoningConfig{Budget: int(budget)}
	case "adaptive":
		if hasBudget {
			d.Fail("thinking.budget_tokens", "adaptive thinking takes output_config.effort, not a budget")
			return
		}
		d.opts.AdaptiveThinking = true
		d.req.Reasoning = new(fantasy.ReasoningConfig)
	case "disabled":
		if display != "" || hasBudget {
			d.Fail("thinking", "disabled thinking takes no other member")
			return
		}
		d.req.Reasoning = &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}
	default:
		d.Fail("thinking.type", "unsupported thinking type "+typ)
	}
}

func (d *requestDecoder) tools(raw jsontext.Value) {
	d.List("tools", raw, func(where string, v jsontext.Value) {
		var typ string
		var schema jsontext.Value
		var spec fantasy.ToolSpec
		d.With(where, v, func(name string) {
			switch name {
			case "type":
				// custom is the default, and this API's own name for a client
				// tool: in ToolSpec.Extra it would replace another API's.
				typ = d.Text(d.At, d.Raw())
			case "name":
				spec.Name = d.StrRequired()
			case "description":
				if d.D.PeekKind() == 'n' { // null is an absent description
					d.ReadErr(d.D.SkipValue())
				} else {
					spec.Description = d.StrRequired()
				}
			case "input_schema":
				schema = d.Raw()
			case "cache_control":
				if d.D.PeekKind() == 'n' {
					d.ReadErr(d.D.SkipValue())
					break
				}
				c := new(CacheControl)
				d.ReadErr(jsonr.Object(d.D, &d.S, API, func(n []byte) error {
					if string(n) == "type" {
						c.Type, _ = jsonr.String(d.D, &d.S, API)
					} else if string(n) == "ttl" {
						c.TTL, _ = jsonr.String(d.D, &d.S, API)
					} else {
						d.Fail(d.At+"."+string(n), "cache_control member "+string(n)+" cannot be represented")
					}
					return nil
				}))
				spec.Cache = d.cache(where, c)
			default:
				// Unknown members of a client tool travel in ToolSpec.Extra,
				// which refuses ambiguous keys as any passthrough does.
				d.ExtraMember([]byte(name), &spec.Extra)
			}
		}, false)
		switch {
		case d.Err != nil:
		case typ != "" && typ != "custom":
			// A server tool keeps the whole list in Extra; see DecodeRequest.
			d.foreignTools = true
		case spec.Name == "":
			d.Fail(where+".name", "tool requires a name")
		case schema.Kind() != '{':
			d.Fail(where+".input_schema", "a client tool requires an input_schema object")
		case d.RawOK(where+".input_schema", schema):
			// The schema travels back as it is; see Extra.
			spec.Schema = schema
			d.req.Tools = append(d.req.Tools, spec)
		}
	})
}

// toolChoice decodes tool_choice once the tools are known.
func (d *requestDecoder) toolChoice(v jsontext.Value) {
	typ, name := "", ""
	d.With("tool_choice", v, func(member string) {
		switch member {
		case "type":
			typ = d.StrRequired()
		case "name":
			name = d.StrRequired()
		case "disable_parallel_tool_use":
			t, err := d.D.ReadToken()
			if err != nil {
				d.ReadErr(err)
			} else if t.Kind() != 'f' && t.Kind() != 'n' {
				if t.Kind() != 't' {
					d.Fail(d.At, d.At+" must be a boolean")
					return
				}
				d.req.ParallelToolCalls = new(bool) // false: one call a turn
			}
		default:
			d.Fail(d.At, "tool_choice member "+member+" cannot be represented")
		}
	}, false)
	if d.Err != nil {
		return
	}
	c := &d.req.ToolChoice
	switch typ {
	case "auto":
		c.Mode = fantasy.ToolAuto
	case "none":
		c.Mode = fantasy.ToolNone
	case "any":
		c.Mode = fantasy.ToolRequired
	case "tool":
		if name == "" {
			d.Fail("tool_choice.name", "tool choice of type tool requires a name")
			return
		}
		c.Mode, c.Name = fantasy.ToolNamed, name
	default:
		d.Fail("tool_choice.type", "unsupported tool_choice type "+typ)
		return
	}
	if d.foreignTools && len(d.req.Tools) == 0 {
		// The converter sends auto only with tools it models itself.
		d.Extra("tool_choice", v, &d.opts.Extra)
	}
}

// samplers rejects a sampler other than the API default with thinking on:
// the API rejects it, and the client encoder would drop it unsaid.
func (d *requestDecoder) samplers() {
	if rc := d.req.Reasoning; rc == nil || rc.Effort == fantasy.EffortNone {
		return
	}
	for _, s := range []struct {
		name string
		v    *float64
	}{
		{"temperature", d.req.Temperature}, {"top_p", d.req.TopP},
	} {
		if s.v != nil && *s.v != 1 {
			d.Fail(s.name, s.name+" must be 1 or unset with thinking on; the Messages API rejects any other value")
			return
		}
	}
	if d.req.TopK != nil {
		d.Fail("top_k", "top_k must be unset with thinking on; the Messages API rejects any value")
	}
}

// outputConfig decodes output_config once thinking is known: an effort
// needs adaptive thinking, and a format must be a JSON schema. Anything
// else keeps the whole member in Extra.
func (d *requestDecoder) outputConfig(v jsontext.Value) {
	var effort string
	var schema jsontext.Value
	members, modeled := 0, 0
	d.With("output_config", v, func(name string) {
		members++
		switch name {
		case "effort":
			effort = d.StrRequired()
		case "format":
			schema = jsonSchema(d.Raw())
		default:
			d.Raw() // read past: the whole member stays in Extra
		}
	}, false)
	if d.Err != nil {
		return
	}
	if e := decodeEffort(effort); effort != "" && d.opts.AdaptiveThinking && effortLevel(e) == effort {
		d.req.Reasoning.Effort = e
		modeled++
	}
	if schema != nil {
		d.req.Output = &fantasy.OutputSchema{Schema: schema}
		modeled++
	}
	if members > modeled {
		d.Extra("output_config", v, &d.opts.Extra)
	}
}

// jsonSchema returns the schema of a JSON schema output format, or nil for
// any other format, a schema that repeats an object member name included:
// outputConfig then keeps the whole output_config in Extra, which refuses it.
func jsonSchema(format jsontext.Value) jsontext.Value {
	var typ string
	var schema jsontext.Value
	members := 0
	var s []byte
	dec := reqdec.Sub(format)
	_ = jsonr.Object(dec, &s, API, func(name []byte) error {
		members++
		switch string(name) {
		case "type":
			typ, _ = jsonr.String(dec, &s, API)
		case "schema":
			schema, _ = jsonr.Raw(dec)
		default:
			return dec.SkipValue()
		}
		return nil
	})
	if typ != "json_schema" || members != 2 || schema.Kind() != '{' || jsonr.HasDuplicateNames(schema) {
		return nil
	}
	return schema
}

// decodeEffort maps output_config.effort to an effort; an unknown level maps
// to EffortAuto, which effortLevel does not write back.
func decodeEffort(level string) fantasy.Effort {
	if level == "max" {
		return fantasy.EffortMax // Anthropic's level above xhigh
	}
	e, _ := reqdec.ParseEffort(level)
	return e
}

// finish decodes the members that depended on later ones, marks reasoning
// and provider blocks as made by this API, and validates the request shape.
func (d *requestDecoder) finish() {
	switch {
	case d.req.Model == "":
		d.Fail("model", "model must not be empty")
	case strings.Contains(d.req.Model, "#"):
		// fantasy marks reasoning and provider blocks "api:model" and reads
		// "#" there as the start of an app's own tag.
		d.Fail("model", `model must not contain "#": it would make replayed thinking and provider blocks look tagged`)
	case !d.hasMaxTokens:
		d.Fail("max_tokens", "max_tokens is required")
	case d.req.MaxTokens <= 0:
		d.Fail("max_tokens", "max_tokens must be a positive integer")
	case len(d.req.Messages) == 0:
		d.Fail("messages", "messages must hold at least one message")
	}
	if d.Err != nil {
		return
	}
	if d.rawTools != nil && d.foreignTools {
		d.Extra("tools", d.rawTools, &d.opts.Extra)
	}
	d.rawTools = nil
	if d.rawToolChoice != nil {
		d.toolChoice(d.rawToolChoice)
	}
	if d.rawOutputConfig != nil {
		d.outputConfig(d.rawOutputConfig)
	}
	d.samplers()
	if d.Err != nil {
		return
	}
	producer := fantasy.ProducerOf(API, d.req.Model)
	for i := range d.req.Messages {
		for j := range d.req.Messages[i].Parts {
			markProducer(&d.req.Messages[i].Parts[j], producer)
		}
	}
	for i := range d.req.System {
		markProducer(&d.req.System[i], producer)
	}
	d.req.Options = []fantasy.Option{d.opts}
}

// markProducer records the API and model that made the reasoning and
// provider blocks in p and its tool result, so each replays to the
// request's own model.
func markProducer(p *fantasy.Part, producer string) {
	if p.Reasoning != nil && p.Reasoning.Producer == "" {
		p.Reasoning.Producer = producer
	}
	if p.Provider != nil && p.Provider.Producer == "" {
		p.Provider.Producer = producer
	}
	if p.ToolResult != nil {
		for i := range p.ToolResult.Parts {
			markProducer(&p.ToolResult.Parts[i], producer)
		}
	}
}
