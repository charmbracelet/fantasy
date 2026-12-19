package messages

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// DecodeRequest decodes an Anthropic Messages request. Unknown top-level
// members are retained in Request.Extra; unknown members of a client tool
// travel in ToolSpec.Extra. stream stays in Extra too: fantasy.Request has
// no such field, and a gateway reads it there.
//
// Content is read by the package's own wire decoder, then mapped: system
// is hoisted to Request.System; user and assistant messages map to fantasy
// roles, and each tool_result block to a tool result part inside the user
// message that carries it, which is how the client sends it back.
// cache_control becomes a cache hint on the part or tool it marks.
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
// source; a document context; a tool_use whose input is not an object; a
// tool_choice or thinking type this package cannot name. Two members carry
// nothing a request needs and are left out: citations on a text block, which
// are output, and empty text blocks, which the API rejects.
//
// An image or document fetched by url has no media type on the wire. It
// becomes a file of type image/* or application/pdf, the only kinds the API
// fetches, and each maps back to its block. Tools are client tools (type
// absent or custom) and need input_schema. A list that holds a server tool
// (web_search_...) is kept whole in Extra["tools"], since fantasy cannot
// model it faithfully; Extra["tools"] wins over Request.Tools on encode, so
// edit it there.
//
// thinking sets Request.Reasoning: enabled with its budget, disabled as
// EffortNone, adaptive through *Options, where output_config.effort gives
// the effort. metadata.user_id is Options.User; a metadata with any other
// member stays whole in Extra["metadata"], as does an output_config this
// package cannot model (an effort without adaptive thinking, a format that
// is not a JSON schema). tool_choice maps to fantasy.ToolChoice, and
// disable_parallel_tool_use true to *Options.
//
// Last, NewRequest runs over the result: what the converter cannot send,
// such as forced tool choice with thinking on or a budget above max_tokens,
// is rejected here with the converter's own error. Everything DecodeRequest
// accepts therefore re-encodes.
func DecodeRequest(body []byte) (*fantasy.Request, error) {
	d := requestDecoder{req: &fantasy.Request{}, opts: &Options{}}
	d.d = jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true))
	if d.d.PeekKind() != '{' {
		return nil, invalid("", "request body must be a JSON object")
	}
	if err := jsonr.Object(d.d, &d.s, API, d.member); err != nil && d.err == nil {
		d.readErr(err)
	}
	if d.err == nil {
		if _, err := d.d.ReadToken(); !errors.Is(err, io.EOF) {
			d.fail("", "invalid JSON: trailing data after the request object")
		}
	}
	d.finish()
	if d.err != nil {
		return nil, d.err
	}
	if _, err := NewRequest(d.req, nil); err != nil {
		return nil, err
	}
	return d.req, nil
}

// requestDecoder reads the body with one jsontext decoder; at names the
// member being read, for errors. The first failure is kept in err.
type requestDecoder struct {
	d    *jsontext.Decoder
	s    []byte
	at   string
	req  *fantasy.Request
	opts *Options
	err  *fantasy.Error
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

func (d *requestDecoder) fail(param, msg string) {
	if d.err == nil {
		d.err = invalid(param, msg)
	}
}

// readErr maps a failed read of the member at to the request error.
func (d *requestDecoder) readErr(err error) {
	if err == nil || d.err != nil {
		return
	}
	msg := strings.TrimPrefix(strings.TrimPrefix(err.Error(), API+": "), "jsontext: ")
	if d.at == "" {
		msg = "invalid JSON: " + msg
	}
	d.fail(d.at, msg)
}

func (d *requestDecoder) member(name []byte) error {
	n := string(name)
	d.at = n
	switch n {
	case "model":
		d.req.Model = d.str()
	case "max_tokens":
		d.hasMaxTokens = true
		v, err := jsonr.Int(d.d, API)
		d.readErr(err)
		d.req.MaxTokens = int(v)
	case "system", "messages":
		var c Content
		if n == "messages" && d.d.PeekKind() != '[' {
			d.fail("messages", "messages must be an array")
		}
		d.readErr(c.UnmarshalJSONFrom(d.d))
		d.at = n
		if n == "system" {
			d.system(c)
		} else {
			d.messages(c)
		}
	case "tools":
		d.rawTools = d.raw()
		d.tools(d.rawTools)
	case "tool_choice":
		if v := d.raw(); v.Kind() == '{' {
			d.rawToolChoice = v
		} else if v.Kind() != 0 && v.Kind() != 'n' {
			d.fail("tool_choice", "tool_choice must be an object or null")
		}
	case "temperature":
		d.req.Temperature = d.number(false)
	case "top_p":
		d.req.TopP = d.number(false)
	case "top_k":
		if v := d.number(true); v != nil {
			d.req.TopK = new(int)
			*d.req.TopK = int(*v)
		}
	case "stop_sequences":
		d.list("stop_sequences", d.raw(), func(where string, v jsontext.Value) {
			if s := d.text(where, v); s != "" {
				d.req.Stop = append(d.req.Stop, s)
			} else {
				d.fail(where, "a stop sequence must be a non-empty string")
			}
		})
	case "thinking":
		d.thinking(d.raw())
	case "output_config":
		d.rawOutputConfig = d.raw()
	case "metadata":
		d.metadata(d.raw())
	default:
		// stream included: the client sets it, a gateway reads it here.
		d.readErr(jsonr.Extra(d.d, &d.req.Extra, name))
	}
	if d.err != nil {
		return d.err // never a typed nil *fantasy.Error: that is a non-nil error
	}
	return nil
}

// str reads a string member; null and any other type fail.
func (d *requestDecoder) str() string {
	if d.d.PeekKind() != '"' {
		d.fail(d.at, d.at+" must be a string")
		return ""
	}
	s, err := jsonr.String(d.d, &d.s, API)
	d.readErr(err)
	return s
}

// raw reads any member as a copy that outlives the next read.
func (d *requestDecoder) raw() jsontext.Value {
	v, err := jsonr.Raw(d.d)
	d.readErr(err)
	return v
}

// number reads a number or null. integral rejects a fraction or exponent.
func (d *requestDecoder) number(integral bool) *float64 {
	t, err := d.d.ReadToken()
	if err != nil {
		d.readErr(err)
		return nil
	}
	if t.Kind() == 'n' {
		return nil
	}
	if t.Kind() != '0' || integral && strings.ContainsAny(t.String(), ".eE") {
		d.fail(d.at, d.at+" must be a number or null")
		return nil
	}
	f, err := t.Float()
	if err != nil {
		d.fail(d.at, d.at+" must be a number or null")
		return nil
	}
	return &f
}

// text is the string value v; any other value fails at where.
func (d *requestDecoder) text(where string, v jsontext.Value) string {
	d.at = where
	if v.Kind() != '"' {
		d.fail(where, where+" must be a string")
		return ""
	}
	b, err := jsontext.AppendUnquote(nil, v)
	d.readErr(err)
	return string(b)
}

// list calls f with each element of the array v, named by its index.
func (d *requestDecoder) list(where string, v jsontext.Value, f func(where string, v jsontext.Value)) {
	if v.Kind() != '[' {
		d.fail(where, where+" must be an array")
		return
	}
	dec := subDecoder(v)
	dec.ReadToken()
	for i := 0; dec.PeekKind() != ']'; i++ {
		e, err := dec.ReadValue()
		d.at = where
		if err != nil {
			d.readErr(err)
			return
		}
		f(where+"["+strconv.Itoa(i)+"]", bytes.Clone(e))
		if d.err != nil {
			return
		}
	}
}

// with hands each member of the object v to f, which reads the value from
// d.d. The walk stops at the first failure.
func (d *requestDecoder) with(where string, v jsontext.Value, f func(name string)) {
	d.at = where
	if v.Kind() != '{' {
		d.fail(where, where+" must be an object")
		return
	}
	outer := d.d
	d.d = subDecoder(v)
	err := jsonr.Object(d.d, &d.s, API, func(name []byte) error {
		d.at = where + "." + string(name)
		f(string(name))
		if d.err != nil {
			return errStop
		}
		return nil
	})
	d.d, d.at = outer, where
	if !errors.Is(err, errStop) {
		d.readErr(err)
	}
}

var errStop = errors.New("stop reading this object")

func subDecoder(v jsontext.Value) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
}

func (d *requestDecoder) system(c Content) {
	var parts []fantasy.Part
	for i := range c {
		p, ok := d.part("system["+strconv.Itoa(i)+"]", fantasy.RoleUser, &c[i])
		if !ok {
			continue
		}
		if p.Kind != fantasy.PartText {
			d.fail("system["+strconv.Itoa(i)+"]", "system blocks must be text")
			return
		}
		parts = append(parts, p)
	}
	d.req.System = parts
}

// messages maps each turn. The wire decoder treats a message as a block of
// unknown type and keeps it whole in Raw, so each is walked from there.
func (d *requestDecoder) messages(c Content) {
	for i := range c {
		where := "messages[" + strconv.Itoa(i) + "]"
		var role fantasy.Role
		var content Content
		d.with(where, c[i].Raw, func(name string) {
			switch name {
			case "role":
				switch r := d.str(); r {
				case "user":
					role = fantasy.RoleUser
				case "assistant":
					role = fantasy.RoleAssistant
				default:
					d.fail(d.at, "unknown message role "+r)
				}
			case "content":
				d.readErr(content.UnmarshalJSONFrom(d.d))
			default:
				d.fail(d.at, "message member "+name+" cannot be represented")
			}
		})
		if d.err != nil {
			return
		}
		parts := d.parts(where+".content", role, content)
		if role == 0 || len(parts) == 0 {
			d.fail(where+".content", "message requires a role and non-empty content")
			return
		}
		d.req.Messages = append(d.req.Messages, fantasy.Message{Role: role, Parts: parts})
	}
}

// parts maps the blocks of c for a message of role; blocks that carry
// nothing (empty text) are left out.
func (d *requestDecoder) parts(where string, role fantasy.Role, c Content) []fantasy.Part {
	var parts []fantasy.Part
	for i := range c {
		if p, ok := d.part(where+"["+strconv.Itoa(i)+"]", role, &c[i]); ok {
			parts = append(parts, p)
		}
	}
	return parts
}

// part maps one content block of a message of role. ok is false for a block
// that carries nothing.
func (d *requestDecoder) part(where string, role fantasy.Role, b *ContentBlock) (fantasy.Part, bool) {
	d.at = where
	for name := range b.Extra {
		if name == "citations" && b.Type == BlockText {
			continue // output: a request never sends citations back
		}
		d.fail(where+"."+name, b.Type+" block member "+name+" cannot be represented")
		return fantasy.Part{}, false
	}
	// only enforces where the API accepts the block.
	only := func(roles ...fantasy.Role) bool {
		for _, r := range roles {
			if role == r {
				return true
			}
		}
		d.fail(where+".type", "a "+b.Type+" block is not valid in a "+role.String()+" message")
		return false
	}
	var p fantasy.Part
	switch b.Type {
	case "":
		d.fail(where, "content block requires a type")
	case BlockText:
		if b.Text != "" {
			return fantasy.Part{Kind: fantasy.PartText, Text: b.Text, Cache: d.cache(where, b.CacheControl)}, true
		}
	case BlockImage, BlockDocument:
		if b.Context != "" {
			d.fail(where+".context", "a document context cannot be represented")
		} else if only(fantasy.RoleUser, fantasy.RoleTool) {
			return fantasy.Part{Kind: fantasy.PartFile, File: d.file(where, b), Cache: d.cache(where, b.CacheControl)}, true
		}
	case BlockToolUse:
		if only(fantasy.RoleAssistant) {
			switch {
			case b.ID == "" || b.Name == "":
				d.fail(where, "tool_use block requires an id and a name")
			case b.Input.Kind() != '{':
				d.fail(where+".input", "tool_use input must be an object")
			default:
				p = fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: b.ID, Name: b.Name, Input: b.Input}}
			}
		}
	case BlockToolResult:
		if only(fantasy.RoleUser) && b.ToolUseID != "" {
			res := &fantasy.ToolResult{CallID: b.ToolUseID, IsError: b.IsError}
			res.Parts = d.parts(where+".content", fantasy.RoleTool, b.Content)
			p = fantasy.Part{Kind: fantasy.PartToolResult, ToolResult: res}
		} else if d.err == nil {
			d.fail(where+".tool_use_id", "tool_result block requires a tool_use_id")
		}
	case BlockThinking, BlockRedactedThinking:
		if only(fantasy.RoleAssistant) {
			r := new(fantasy.Reasoning)
			if b.Type == BlockRedactedThinking {
				r.Encrypted = []byte(b.Data)
				if b.Data == "" {
					d.fail(where+".data", "redacted_thinking block requires data")
				}
			} else {
				// Unsigned thinking would be dropped by the converter, which
				// changes the history: reject it as the API does.
				r.Text, r.Signature = b.Thinking, []byte(b.Signature)
				if b.Signature == "" {
					d.fail(where+".signature", "a thinking block needs its signature to be replayed")
				}
			}
			p = fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: r}
		}
	default:
		// A type this package does not model replays verbatim, from an
		// assistant message: the client converter drops provider blocks
		// anywhere else, such as inside a tool_result.
		if !only(fantasy.RoleAssistant) {
			return fantasy.Part{}, false
		}
		return fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.Provider{Type: b.Type, Data: b.Raw}}, true
	}
	if d.err != nil || p.Kind == 0 {
		return fantasy.Part{}, false // a failed block, or empty text
	}
	p.Cache = d.cache(where, b.CacheControl)
	return p, true
}

// file maps an image or document source. The wire has no media type for a
// fetched file: image/* and application/pdf are what the API fetches, and
// each maps back to its block.
func (d *requestDecoder) file(where string, b *ContentBlock) *fantasy.File {
	s := b.Source
	if s == nil {
		return d.textDocument(where, b)
	}
	for name := range s.Extra {
		d.fail(where+".source."+name, "source member "+name+" cannot be represented")
		return nil
	}
	switch {
	case s.Type == "url" && s.URL != "":
		if b.Type == BlockImage {
			return &fantasy.File{MediaType: "image/*", URL: s.URL}
		}
		return &fantasy.File{MediaType: "application/pdf", URL: s.URL, Name: b.Title}
	case (s.Type == "base64" || s.Type == "text") && s.MediaType != "": // empty data is an empty file
		data := []byte(s.Data)
		if s.Type == "base64" {
			var err error
			if data, err = base64.StdEncoding.DecodeString(s.Data); err != nil {
				d.fail(where+".source.data", "source data is not valid base64")
				return nil
			}
		}
		return &fantasy.File{MediaType: s.MediaType, Data: data, Name: b.Title}
	}
	d.fail(where+".source", "unsupported "+b.Type+" source")
	return nil
}

// textDocument maps a document that holds text blocks instead of a source,
// the older text document shape, to one text/plain file: the client sends
// it back as a text source, which means the same to the model.
func (d *requestDecoder) textDocument(where string, b *ContentBlock) *fantasy.File {
	if b.Type != BlockDocument || len(b.Content) == 0 {
		d.fail(where+".source", b.Type+" block requires a source")
		return nil
	}
	var text []string
	for i := range b.Content {
		c := &b.Content[i]
		if c.Type != BlockText || len(c.Extra) > 0 || c.CacheControl != nil {
			d.fail(where+".content["+strconv.Itoa(i)+"]", "document content must hold plain text blocks")
			return nil
		}
		text = append(text, c.Text)
	}
	return &fantasy.File{MediaType: "text/plain", Data: []byte(strings.Join(text, "\n")), Name: b.Title}
}

// cache maps a cache_control object. An absent ttl is the API default, which
// a zero TTL means.
func (d *requestDecoder) cache(where string, c *CacheControl) *fantasy.CacheHint {
	if c == nil {
		return nil
	}
	d.at = where + ".cache_control"
	switch {
	case c.Type != "ephemeral":
		d.fail(d.at+".type", "unsupported cache_control type "+c.Type)
	case c.TTL == "":
		return new(fantasy.CacheHint)
	case c.TTL == "5m":
		return &fantasy.CacheHint{TTL: 5 * time.Minute}
	case c.TTL == "1h":
		return &fantasy.CacheHint{TTL: time.Hour}
	default:
		d.fail(d.at+".ttl", "unsupported cache_control ttl "+c.TTL)
	}
	return nil
}

// metadata keeps a lone user id in Options.User; anything else stays whole
// in Extra.
func (d *requestDecoder) metadata(v jsontext.Value) {
	var user string
	members := 0
	d.with("metadata", v, func(name string) {
		members++
		if name == "user_id" {
			user = d.str()
		}
	})
	if d.err != nil {
		return
	}
	if members == 1 && user != "" {
		d.opts.User = user
	} else {
		d.topExtra("metadata", v)
	}
}

func (d *requestDecoder) thinking(v jsontext.Value) {
	var typ, display string
	var budget int64
	hasBudget := false
	d.with("thinking", v, func(name string) {
		switch name {
		case "type":
			typ = d.str()
		case "display":
			display = d.str()
		case "budget_tokens":
			var err error
			budget, err = jsonr.Int(d.d, API)
			d.readErr(err)
			hasBudget = true
		default:
			d.fail(d.at, "thinking member "+name+" cannot be represented")
		}
	})
	if display != "" {
		d.opts.ThinkingDisplay = display
	}
	switch typ {
	case "enabled":
		if !hasBudget || budget <= 0 {
			d.fail("thinking.budget_tokens", "enabled thinking requires a positive budget_tokens")
			return
		}
		d.req.Reasoning = &fantasy.ReasoningConfig{Budget: int(budget)}
	case "adaptive":
		if hasBudget {
			d.fail("thinking.budget_tokens", "adaptive thinking takes output_config.effort, not a budget")
			return
		}
		d.opts.AdaptiveThinking = true
		d.req.Reasoning = new(fantasy.ReasoningConfig)
	case "disabled":
		if display != "" || hasBudget {
			d.fail("thinking", "disabled thinking takes no other member")
			return
		}
		d.req.Reasoning = &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}
	default:
		d.fail("thinking.type", "unsupported thinking type "+typ)
	}
}

func (d *requestDecoder) tools(raw jsontext.Value) {
	d.list("tools", raw, func(where string, v jsontext.Value) {
		var typ string
		var schema jsontext.Value
		var spec fantasy.ToolSpec
		d.with(where, v, func(name string) {
			switch name {
			case "type":
				raw := d.raw()
				if typ = d.text(d.at, raw); typ == "custom" {
					// The one tool type a ToolSpec can send back.
					spec.Extra = map[string]jsontext.Value{"type": raw}
				}
			case "name":
				spec.Name = d.str()
			case "description":
				spec.Description = d.str()
			case "input_schema":
				schema = d.raw()
			case "cache_control":
				c := new(CacheControl)
				d.readErr(jsonr.Object(d.d, &d.s, API, func(n []byte) error {
					if string(n) == "type" {
						c.Type, _ = jsonr.String(d.d, &d.s, API)
					} else if string(n) == "ttl" {
						c.TTL, _ = jsonr.String(d.d, &d.s, API)
					} else {
						d.fail(d.at+"."+string(n), "cache_control member "+string(n)+" cannot be represented")
					}
					return nil
				}))
				spec.Cache = d.cache(where, c)
			default:
				// Unknown members of a client tool travel in ToolSpec.Extra.
				d.readErr(jsonr.Extra(d.d, &spec.Extra, []byte(name)))
			}
		})
		switch {
		case d.err != nil:
		case typ != "" && typ != "custom":
			// A server tool keeps the whole list in Extra; see DecodeRequest.
			d.foreignTools = true
		case spec.Name == "":
			d.fail(where+".name", "tool requires a name")
		case schema.Kind() != '{':
			d.fail(where+".input_schema", "a client tool requires an input_schema object")
		default:
			spec.Schema = schema
			d.req.Tools = append(d.req.Tools, spec)
		}
	})
}

// toolChoice decodes tool_choice once the tools are known.
func (d *requestDecoder) toolChoice(v jsontext.Value) {
	var typ, name string
	d.with("tool_choice", v, func(member string) {
		switch member {
		case "type":
			typ = d.str()
		case "name":
			name = d.str()
		case "disable_parallel_tool_use":
			t, err := d.d.ReadToken()
			if err != nil {
				d.readErr(err)
			} else if t.Kind() != 'f' && t.Kind() != 'n' {
				if t.Kind() != 't' {
					d.fail(d.at, d.at+" must be a boolean")
					return
				}
				d.opts.ParallelToolCalls = new(bool) // false: one call a turn
			}
		default:
			d.fail(d.at, "tool_choice member "+member+" cannot be represented")
		}
	})
	if d.err != nil {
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
			d.fail("tool_choice.name", "tool choice of type tool requires a name")
			return
		}
		c.Mode, c.Name = fantasy.ToolNamed, name
	default:
		d.fail("tool_choice.type", "unsupported tool_choice type "+typ)
		return
	}
	if d.foreignTools && len(d.req.Tools) == 0 {
		// The converter sends auto only with tools it models itself.
		d.topExtra("tool_choice", v)
	}
}

// outputConfig decodes output_config once thinking is known: an effort
// needs adaptive thinking, and a format must be a JSON schema. Anything
// else keeps the whole member in Extra.
func (d *requestDecoder) outputConfig(v jsontext.Value) {
	var effort string
	var schema jsontext.Value
	members, modeled := 0, 0
	d.with("output_config", v, func(name string) {
		members++
		if name == "effort" {
			effort = d.str()
		} else if name == "format" {
			schema = jsonSchema(d.raw())
		}
	})
	if d.err != nil {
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
		d.topExtra("output_config", v)
	}
}

// jsonSchema returns the schema of a JSON schema output format, or nil for
// any other format.
func jsonSchema(format jsontext.Value) jsontext.Value {
	var typ string
	var schema jsontext.Value
	members := 0
	var s []byte
	dec := subDecoder(format)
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
	if typ != "json_schema" || members != 2 || schema.Kind() != '{' {
		return nil
	}
	return schema
}

// decodeEffort maps output_config.effort to an effort; an unknown level maps
// to EffortDefault, which effortLevel does not write back.
func decodeEffort(level string) fantasy.Effort {
	switch level {
	case "low":
		return fantasy.EffortLow
	case "medium":
		return fantasy.EffortMedium
	case "high":
		return fantasy.EffortHigh
	case "xhigh":
		return fantasy.EffortXHigh
	case "max":
		return fantasy.EffortMax
	}
	return fantasy.EffortDefault
}

func (d *requestDecoder) topExtra(name string, v jsontext.Value) {
	if d.req.Extra == nil {
		d.req.Extra = make(map[string]jsontext.Value)
	}
	d.req.Extra[name] = v
}

// finish decodes the members that depended on later ones, marks reasoning
// and provider blocks as made by this API, and validates the request shape.
func (d *requestDecoder) finish() {
	switch {
	case d.req.Model == "":
		d.fail("model", "model must not be empty")
	case strings.Contains(d.req.Model, "#"):
		// fantasy marks reasoning and provider blocks "api:model" and reads
		// "#" there as the start of an app's own tag.
		d.fail("model", `model must not contain "#": it would make replayed thinking and provider blocks look tagged`)
	case !d.hasMaxTokens:
		d.fail("max_tokens", "max_tokens is required")
	case d.req.MaxTokens <= 0:
		d.fail("max_tokens", "max_tokens must be a positive integer")
	case len(d.req.Messages) == 0:
		d.fail("messages", "messages must hold at least one message")
	}
	if d.err != nil {
		return
	}
	if d.rawTools != nil && d.foreignTools {
		d.topExtra("tools", d.rawTools)
	}
	d.rawTools = nil
	if d.rawToolChoice != nil {
		d.toolChoice(d.rawToolChoice)
	}
	if d.rawOutputConfig != nil {
		d.outputConfig(d.rawOutputConfig)
	}
	if d.err != nil {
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
