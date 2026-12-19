package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// DecodeRequest decodes an OpenAI Responses request. Unknown top-level
// members are retained in Request.Extra, as is stream (the client sets it;
// a gateway reads it there) and metadata, which has no typed member.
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
func DecodeRequest(body []byte) (*fantasy.Request, error) {
	d := requestDecoder{req: &fantasy.Request{}, opts: &Options{}}
	d.d = jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true))
	if d.d.PeekKind() != '{' {
		return nil, invalid("", "request body must be a JSON object")
	}
	err := jsonr.Object(d.d, &d.s, API, d.member)
	if d.err == nil {
		if err != nil {
			d.readErr(err)
		} else if _, err := d.d.ReadToken(); !errors.Is(err, io.EOF) {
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
	// names holds the top-level member names read so far: a repeated name
	// is rejected rather than merged.
	names nameSet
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
	strictSeen  bool
	strictState byte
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

const (
	strictAbsent byte = iota
	strictNull
	strictFalse
	strictTrue
)

// nameSet remembers the names seen so far. A request has fewer than eight
// members on the usual path, so a fixed array avoids a map allocation and
// only overflow falls back to one.
type nameSet struct {
	small [8]string
	n     int
	big   map[string]struct{}
}

// seen records name and reports whether it was already there.
func (s *nameSet) seen(name string) bool {
	if s.big != nil {
		if _, ok := s.big[name]; ok {
			return true
		}
		s.big[name] = struct{}{}
		return false
	}
	for _, v := range s.small[:s.n] {
		if v == name {
			return true
		}
	}
	if s.n < len(s.small) {
		s.small[s.n] = name
		s.n++
		return false
	}
	s.big = make(map[string]struct{}, 2*len(s.small))
	for _, v := range s.small {
		s.big[v] = struct{}{}
	}
	s.big[name] = struct{}{}
	return false
}

// repeatedName is the error for a member name that appears twice.
func repeatedName(param, name string) *fantasy.Error {
	return invalid(param, "member "+name+" appears twice")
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

// finish applies the rules that depend on the whole body.
func (d *requestDecoder) finish() {
	if d.err != nil {
		return
	}
	// instructions leads System whatever its position in the body, so the
	// re-encoded instructions string does not depend on member order.
	if d.instructions != "" {
		d.req.System = append([]fantasy.Part{fantasy.TextPart(d.instructions)}, d.req.System...)
	}
	if d.req.Model == "" {
		d.fail("model", "model must not be empty")
		return
	}
	if d.items == 0 {
		d.fail("input", "input must not be empty")
		return
	}
	// System and developer messages become instructions; a request holding
	// nothing else would go back out with an empty input, which the API
	// refuses.
	if len(d.req.Messages) == 0 {
		d.fail("input", "input must hold at least one message that is not a system or developer message")
		return
	}
	if d.strictSeen && d.strictState != strictNull {
		v := d.strictState == strictTrue
		d.opts.StrictTools = &v
	}
	if d.toolsRaw {
		d.topExtraValue("tools", d.rawTools)
	}
	if d.hasToolChoice && (d.toolChoiceRaw || !d.toolChoiceNamed && len(d.req.Tools) == 0 && len(d.opts.Tools) == 0) {
		d.topExtraValue("tool_choice", d.rawToolChoice)
	}
	d.req.Options = []fantasy.Option{d.opts}
}

func (d *requestDecoder) member(name []byte) error {
	d.at = string(name)
	if d.names.seen(d.at) {
		d.err = repeatedName(d.at, d.at)
		return d.err
	}
	switch d.at {
	case "model":
		if d.req.Model = d.str(); d.err == nil && d.req.Model == "" {
			d.fail("model", "model must not be empty")
		}
	case "input":
		d.input()
	case "instructions":
		d.instructions = d.str()
	case "tools":
		d.rawTools = d.raw()
		d.tools(d.rawTools)
	case "tool_choice":
		d.toolChoice(d.raw())
	case "max_output_tokens":
		if v := d.integer("max_output_tokens"); v != nil {
			if *v <= 0 {
				d.fail("max_output_tokens", "max_output_tokens must be a positive integer")
			}
			d.req.MaxTokens = int(*v)
		}
	case "temperature":
		if v := d.number("temperature"); v != nil {
			if *v < 0 || *v > 2 {
				d.fail("temperature", "temperature must be between 0 and 2")
			}
			d.req.Temperature = v
		}
	case "top_p":
		if v := d.number("top_p"); v != nil {
			if *v < 0 || *v > 1 {
				d.fail("top_p", "top_p must be between 0 and 1")
			}
			d.req.TopP = v
		}
	case "stream":
		if v := d.raw(); v.Kind() == 't' || v.Kind() == 'f' {
			d.topExtraValue("stream", v)
		} else if v.Kind() != 'n' && d.err == nil {
			d.fail("stream", "stream must be a boolean or null")
		}
	case "reasoning":
		d.reasoning(d.raw())
	case "text":
		d.text(d.raw())
	case "include":
		d.include(d.raw())
	case "parallel_tool_calls":
		d.opts.ParallelToolCalls = d.boolean("parallel_tool_calls")
	case "store":
		d.opts.Store = d.boolean("store")
	case "previous_response_id":
		d.opts.PreviousResponseID = d.str()
	case "max_tool_calls":
		if v := d.integer("max_tool_calls"); v != nil {
			if *v <= 0 {
				d.fail("max_tool_calls", "max_tool_calls must be a positive integer")
			}
			d.opts.MaxToolCalls = int(*v)
		}
	case "user":
		d.opts.User = d.str()
	case "safety_identifier":
		d.opts.SafetyIdentifier = d.str()
	case "prompt_cache_key":
		d.opts.PromptCacheKey = d.str()
	case "service_tier":
		d.opts.ServiceTier = d.str()
	case "metadata":
		if v := d.raw(); v.Kind() == '{' {
			d.topExtraValue("metadata", v)
		} else if v.Kind() != 'n' && d.err == nil {
			d.fail("metadata", "metadata must be an object or null")
		}
	default:
		// A member with an empty name has no meaning to pass through, and
		// as an Extra key it would collide with itself on re-encode.
		if len(name) == 0 {
			d.fail("", "a member has an empty name")
			return d.d.SkipValue()
		}
		d.unknown(name)
	}
	if d.err != nil {
		return d.err // never a typed nil *fantasy.Error: that is a non-nil error
	}
	return nil
}

// unknown keeps a member fantasy does not model, whole, unless it holds a
// repeated member name: the encoder cannot write one back out.
func (d *requestDecoder) unknown(name []byte) {
	key := string(name) // name is invalid after the next read
	v, err := d.d.ReadValue()
	if err != nil {
		d.readErr(err)
		return
	}
	if jsonr.HasDuplicateNames(v) {
		d.fail(key, "a value repeats an object member name, which cannot be passed through")
		return
	}
	d.topExtraValue(key, bytes.Clone(v)) // v is only valid until the next read
}

func (d *requestDecoder) topExtraValue(key string, v jsontext.Value) {
	if d.err == nil && jsonr.HasDuplicateNames(v) {
		d.fail(key, "a value repeats an object member name, which cannot be passed through")
		return
	}
	if d.req.Extra == nil {
		d.req.Extra = make(map[string]jsontext.Value)
	}
	d.req.Extra[key] = v
}

// str reads a string member; null reads as absent and any other type fails.
func (d *requestDecoder) str() string {
	switch d.d.PeekKind() {
	case 'n':
		d.readErr(d.d.SkipValue())
		return ""
	case '"':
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

// boolean reads a boolean or null.
func (d *requestDecoder) boolean(where string) *bool {
	v := d.raw()
	switch v.Kind() {
	case 'n':
		return nil
	case 't':
		return &trueValue
	case 'f':
		return &falseValue
	}
	if d.err == nil {
		d.fail(where, where+" must be a boolean or null")
	}
	return nil
}

var (
	trueValue  = true
	falseValue = false
)

// integer reads an integer or null; a fraction is not one.
func (d *requestDecoder) integer(where string) *int64 {
	t, err := d.d.ReadToken()
	d.readErr(err)
	if err != nil || t.Kind() == 'n' {
		return nil
	}
	if t.Kind() != '0' {
		d.fail(where, where+" must be an integer or null")
		return nil
	}
	n, err := t.Int()
	if err != nil {
		d.fail(where, where+" must be an integer or null")
		return nil
	}
	return &n
}

// number reads a number or null.
func (d *requestDecoder) number(where string) *float64 {
	t, err := d.d.ReadToken()
	d.readErr(err)
	if err != nil || t.Kind() == 'n' {
		return nil
	}
	if t.Kind() != '0' {
		d.fail(where, where+" must be a number or null")
		return nil
	}
	f, err := t.Float()
	if err != nil {
		d.fail(where, where+" must be a number or null")
		return nil
	}
	return &f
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
		f(where+"["+strconv.Itoa(i)+"]", jsontext.Value(bytes.Clone(e)))
		if d.err != nil {
			return
		}
	}
}

// with hands each member of the object v to f, which reads the value from
// d.d. A member name that appears twice is rejected: the map a caller
// fills would silently keep only the last. The walk stops at the first
// failure.
func (d *requestDecoder) with(where string, v jsontext.Value, f func(name string)) {
	d.at = where
	if v.Kind() != '{' {
		d.fail(where, where+" must be an object")
		return
	}
	outer := d.d
	d.d = subDecoder(v)
	var names nameSet
	err := jsonr.Object(d.d, &d.s, API, func(name []byte) error {
		key := string(name)
		if names.seen(key) {
			d.err = repeatedName(where+"."+key, key)
			return errStop
		}
		d.at = where + "." + key
		f(key)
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

var errStop = errors.New("responses: stop reading this object")

func subDecoder(v jsontext.Value) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
}

// unquote is the string value v, "" for any other value.
func unquote(v jsontext.Value) string {
	if v.Kind() != '"' {
		return ""
	}
	b, _ := jsontext.AppendUnquote(nil, v)
	return string(b)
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
		d.fail("tools", "tools must be an array or null")
		return
	}
	n := 0
	d.list("tools", v, func(where string, e jsontext.Value) {
		n++
		members := map[string]jsontext.Value{}
		// Every member's raw value is kept (a function tool's parameters or
		// extra, a built-in tool's settings), and the encoder refuses a value
		// that repeats a member name.
		d.with(where, e, func(name string) {
			raw := d.raw()
			if d.err == nil && jsonr.HasDuplicateNames(raw) {
				d.fail(where+"."+name, "a value repeats an object member name, which cannot be passed through")
			}
			members[name] = raw
		})
		if d.err != nil {
			return
		}
		typ := unquote(members["type"])
		if typ != "" && typ != "function" {
			d.opts.Tools = append(d.opts.Tools, Tool{Type: typ, Extra: members})
			d.anyBuiltin = true
			return
		}
		if d.anyBuiltin {
			d.toolsRaw = true // the client sends built-in tools after function tools
		}
		spec := fantasy.ToolSpec{Name: unquote(members["name"]), Description: unquote(members["description"])}
		if spec.Name == "" {
			d.fail(where+".name", "function tool requires a name")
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
					d.fail(where+".parameters", "parameters must be an object or null")
					return
				}
				spec.Schema = raw
			case "strict":
				state := strictAbsent
				switch raw.Kind() {
				case 'n':
					state = strictNull
				case 't':
					state = strictTrue
				case 'f':
					state = strictFalse
				default:
					d.fail(where+".strict", "strict must be a boolean or null")
					return
				}
				if d.strictSeen && d.strictState != state {
					d.toolsRaw = true
				}
				d.strictSeen, d.strictState = true, state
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
		switch mode := unquote(v); mode {
		case "auto", "none", "required":
			d.req.ToolChoice.Mode = map[string]fantasy.ToolChoiceMode{"auto": fantasy.ToolAuto, "none": fantasy.ToolNone, "required": fantasy.ToolRequired}[mode]
		default:
			d.fail("tool_choice", "unknown tool_choice "+mode)
		}
	case '{':
		var typ, name string
		d.with("tool_choice", v, func(member string) {
			switch member {
			case "type":
				typ = d.str()
			case "name":
				name = d.str()
			default:
				d.fail("tool_choice."+member, "unknown tool_choice member")
			}
		})
		if d.err != nil {
			return
		}
		switch typ {
		case "function":
			if name == "" {
				d.fail("tool_choice.name", "named tool_choice requires name")
				return
			}
			d.req.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: name}
			d.toolChoiceNamed = true
		case "":
			d.fail("tool_choice", "tool_choice requires a type")
		default:
			d.toolChoiceRaw = true
		}
	default:
		d.fail("tool_choice", "tool_choice must be a string, an object, or null")
	}
}

// reasoning maps reasoning.effort and reasoning.summary.
func (d *requestDecoder) reasoning(v jsontext.Value) {
	if v.Kind() == 'n' {
		return
	}
	d.with("reasoning", v, func(name string) {
		raw := d.raw()
		switch name {
		case "effort":
			switch raw.Kind() {
			case 'n':
			case '"':
				d.effort(unquote(raw))
			default:
				d.fail("reasoning.effort", "effort must be a string or null")
			}
		case "summary":
			switch raw.Kind() {
			case 'n':
			case '"':
				switch s := unquote(raw); s {
				case "auto", "concise", "detailed", "none", "":
					d.opts.ReasoningSummary = s
				default:
					d.fail("reasoning.summary", "unknown reasoning summary "+s)
				}
			default:
				d.fail("reasoning.summary", "summary must be a string or null")
			}
		default:
			d.fail("reasoning."+name, "reasoning member "+name+" cannot be represented")
		}
	})
	// A summary without an effort still turns reasoning on; the client
	// then asks for the encrypted content stateless replay needs.
	if d.err == nil && d.req.Reasoning == nil && d.opts.Effort == "" && d.opts.ReasoningSummary != "" && d.opts.ReasoningSummary != "none" {
		d.req.Reasoning = &fantasy.ReasoningConfig{}
	}
}

// effort maps a level fantasy names, or keeps one it does not in Options.
func (d *requestDecoder) effort(level string) {
	for _, e := range effortNames {
		if e.name == level {
			d.req.Reasoning = &fantasy.ReasoningConfig{Effort: e.e}
			return
		}
	}
	d.opts.Effort = level
}

var effortNames = [...]struct {
	e    fantasy.Effort
	name string
}{
	{fantasy.EffortNone, "none"},
	{fantasy.EffortMinimal, "minimal"},
	{fantasy.EffortLow, "low"},
	{fantasy.EffortMedium, "medium"},
	{fantasy.EffortHigh, "high"},
	{fantasy.EffortXHigh, "xhigh"},
}

// text maps text.format json_schema to Request.Output and text.verbosity
// to Options.Verbosity; a text member fantasy cannot model keeps the whole
// object raw in Extra["text"].
func (d *requestDecoder) text(v jsontext.Value) {
	raw := false
	if v.Kind() != 'n' {
		d.with("text", v, func(name string) {
			switch name {
			case "verbosity":
				d.opts.Verbosity = d.str()
			case "format":
				if !d.format(d.raw()) {
					raw = true
				}
			default:
				d.raw()
				raw = true
			}
		})
	}
	if raw && d.err == nil {
		d.topExtraValue("text", v)
	}
}

// format reads text.format; it reports whether fantasy models it. A JSON
// schema without a name or with a description has no faithful carrier.
func (d *requestDecoder) format(v jsontext.Value) bool {
	var out fantasy.OutputSchema
	var strict *bool
	typ, ok := "", true
	if v.Kind() != 'n' {
		d.with("text.format", v, func(name string) {
			switch name {
			case "type":
				typ = d.str()
			case "name":
				out.Name = d.str()
			case "description":
				d.raw()
				ok = false
			case "schema":
				s := d.raw()
				if s.Kind() != '{' && d.err == nil {
					d.fail("text.format.schema", "schema must be an object")
				}
				if d.err == nil && jsonr.HasDuplicateNames(s) {
					d.fail("text.format.schema", "a value repeats an object member name, which cannot be passed through")
				}
				out.Schema = s
			case "strict":
				strict = d.boolean("text.format.strict")
			default:
				d.raw()
				ok = false
			}
		})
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
	d.list("include", v, func(where string, e jsontext.Value) {
		if e.Kind() != '"' {
			d.fail(where, "include values must be strings")
			return
		}
		d.opts.Include = append(d.opts.Include, unquote(e))
		n++
	})
	if n == 0 && d.err == nil {
		d.topExtraValue("include", v)
	}
}
