package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"strconv"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/servercodec"
)

// Decoded is a decoded request and how its client wants the answer sent,
// which is the server's to act on and never part of the request forwarded.
type Decoded struct {
	Request *fantasy.Request
	// Stream is the stream member: answer with WriteStream when true and
	// WriteResponse otherwise.
	Stream bool
	// IncludeUsage is stream_options.include_usage: the client expects the
	// trailing usage chunk (UsageTrailing).
	IncludeUsage bool
}

// EncodeOptions returns the options to answer the request with: model as the
// name the reply carries (empty for the response's own), and the trailing
// usage chunk when the client asked for it.
func (d *Decoded) EncodeOptions(model string) EncodeOptions {
	o := EncodeOptions{Model: model}
	if d != nil && d.IncludeUsage {
		o.Usage = UsageTrailing
	}
	return o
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
// A "models" list, for one, would let OpenRouter ignore a rewritten
// Request.Model. Harmless members go too unless allowed: seed and n are among
// them. Typed Options and Request fields stay, so a request whose raw
// "tools" is dropped still sends the function tools in Request.Tools; allow
// "tool_choice" only along with "tools". What is nested in the request
// (ToolSpec.Extra, provider parts) is not touched.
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

// DecodeRequest decodes an OpenAI Chat Completions request. stream and
// stream_options go in the Decoded result. Every other top-level member
// this package does not model is retained in the Extra of the request's
// *Options, which only a chat-completions client reads. A top-level member
// that appears twice is rejected with ErrInvalidRequest naming it, never
// merged: two messages arrays would become two turns, and two temperatures
// would silently keep the last.
//
// System and developer messages both become Request.System, in order,
// hoisted ahead of Request.Messages; developer is not distinguished on
// replay. System and developer content must be text. Known message members
// that fantasy.Message cannot carry (name, refusal, annotations,
// function_call) are rejected with ErrInvalidRequest rather than silently
// dropped, so a gateway never forwards a falsified history. reasoning_content
// (or its reasoning alias) and reasoning_details decode to Reasoning parts
// and replay as reasoning_content: their wire shape is the one admitted loss. Unknown message and content-part members
// are dropped. A file part with inline data becomes a File part, which any
// API can take; re-encoding writes a PDF or another binary file back as it
// came, and a text file, whose name chat completions has no text part for, as
// its text. A file part this package cannot read (a file_id, a URL), audio,
// unknown content parts and unknown assistant calls become producer-scoped
// Provider parts. An image given by URL has no media type on the wire and is
// an image/*. A tool message may have empty content, but not none.
//
// Function tools fill Request.Tools; unknown outer tool members travel in
// ToolSpec.Extra, while unknown members inside function have no carrier and
// are dropped. A request with a non-function tool, or whose function tools
// disagree on strict (the converter has one strict switch per request),
// keeps the whole raw tools list in Extra["tools"] because fantasy cannot
// model it faithfully; Extra["tools"] wins over Request.Tools on encode, so
// edits to Request.Tools do not take effect for such a request (edit
// Extra["tools"], or delete it when the list holds only representable
// function tools). A response format fantasy cannot model is kept raw in
// Extra["response_format"] the same way. When tool_choice is valid but
// Request.Tools is empty (for example with only built-in tools), the
// converter would omit it, so it is carried in Extra["tool_choice"] instead;
// a gateway forwarding built-in tools must therefore keep that Extra member.
func DecodeRequest(body []byte) (*Decoded, error) {
	d := requestDecoder{req: &fantasy.Request{}, opts: &Options{}}
	d.out.Request = d.req
	d.s.reset(body)
	if d.s.peek() != '{' {
		d.s.skip()
		return nil, invalid("", "request body must be a JSON object")
	}
	d.request()
	if d.err != nil {
		return nil, d.err
	}
	if err := d.s.end(); err != nil {
		return nil, invalid("", "invalid JSON: "+err.Error())
	}
	if d.req.Model == "" {
		return nil, invalid("model", "model must not be empty")
	}
	if d.strictSeen && !d.mixedStrict {
		switch d.strictState {
		case strictFalse, strictTrue:
			v := d.strictState == strictTrue
			d.opts.StrictTools = &v
		}
	}
	if d.foreignTools || d.mixedStrict {
		d.topExtraValue("tools", d.rawTools)
	}
	if d.hasToolChoice && len(d.req.Tools) == 0 {
		d.topExtraValue("tool_choice", d.rawToolChoice)
	}
	if d.err != nil {
		return nil, d.err
	}
	producer := fantasy.ProducerOf(API, d.req.Model)
	for _, m := range d.req.Messages {
		for _, p := range m.Parts {
			if p.Reasoning != nil {
				p.Reasoning.Producer = producer
			}
			if p.Provider != nil {
				p.Provider.Producer = producer
			}
		}
	}
	d.req.Options = []fantasy.Option{d.opts}
	return &d.out, nil
}

type requestDecoder struct {
	s    scanner
	out  Decoded
	req  *fantasy.Request
	opts *Options
	err  *fantasy.Error
	// rawTools is the wire tools array. foreignTools marks one holding a
	// non-function tool fantasy cannot model, and mixedStrict marks function
	// tools whose strict declarations differ; either forces raw passthrough.
	rawTools     jsontext.Value
	foreignTools bool
	mixedStrict  bool
	// Function tool strict is uniform: the wire has one switch per tool but
	// Options.StrictTools has one per request, so a first declaration is
	// remembered and a disagreement switches the request to raw passthrough.
	strictSeen  bool
	strictState byte
	// tool_choice is kept raw when Request.Tools ends up empty, since the
	// converter would otherwise omit it.
	rawToolChoice jsontext.Value
	hasToolChoice bool
	// names holds the top-level member names read so far.
	names nameSet
}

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

const (
	strictAbsent byte = iota
	strictNull
	strictFalse
	strictTrue
)

//go:noinline // one shared error path keeps the many validation sites small
func (d *requestDecoder) fail(param, msg string) {
	if d.err == nil {
		d.err = invalid(param, msg)
	}
	d.s.fail(errSyntax)
}

func (d *requestDecoder) request() {
	s := &d.s
	for k := s.first(); k != nil; k = s.next() {
		name := string(k)
		if d.names.seen(name) {
			d.fail(name, "member "+name+" appears twice")
			return
		}
		switch name {
		case "model":
			d.req.Model = s.str("")
		case "messages":
			d.messages()
		case "tools":
			d.rawTools = bytes.Clone(s.skip())
			d.tools(d.rawTools)
		case "tool_choice":
			d.toolChoice()
		case "temperature":
			d.req.Temperature = d.optFloat("temperature")
		case "top_p":
			d.req.TopP = d.optFloat("top_p")
		case "max_tokens":
			if v, ok := d.optInt("max_tokens"); ok {
				d.req.MaxTokens = int(v)
			}
		case "max_completion_tokens":
			if v, ok := d.optInt("max_completion_tokens"); ok {
				d.req.MaxTokens = int(v)
				d.opts.MaxCompletionTokens = true
			}
		case "stop":
			d.stop()
		case "parallel_tool_calls":
			d.req.ParallelToolCalls = d.optBool("parallel_tool_calls")
		case "stream":
			if v := d.optBool("stream"); v != nil {
				d.out.Stream = *v
			}
		case "stream_options":
			d.streamOptions()
		case "reasoning_effort":
			d.reasoningEffort()
		case "response_format":
			d.responseFormat()
		case "user":
			d.user()
		default:
			d.topExtra(name)
		}
	}
}

// streamOptions reads include_usage. Any other member asks about the
// framing of a stream this package writes its own way, and is dropped.
func (d *requestDecoder) streamOptions() {
	raw := d.s.skip()
	if d.s.err != nil || string(raw) == "null" || d.dupNames("stream_options", raw) {
		return
	}
	if raw[0] != '{' {
		d.fail("stream_options", "stream_options must be an object or null")
		return
	}
	var s scanner
	s.reset(raw)
	for k := s.first(); k != nil; k = s.next() {
		if string(k) != "include_usage" {
			s.skip()
			continue
		}
		v, _, ok := parseOptionalBool(s.skip())
		if !ok {
			d.fail("stream_options.include_usage", "include_usage must be a boolean or null")
			return
		}
		d.out.IncludeUsage = v
	}
}

// user reads the end-user id into Options.User: a string, or null for
// unset.
func (d *requestDecoder) user() {
	switch d.s.peek() {
	case '"':
		d.opts.User = d.s.str("")
	case 'n':
		d.s.skip()
	default:
		d.s.skip()
		d.fail("user", "user must be a string or null")
	}
}

// topExtra keeps an unknown member whole in Options.Extra.
func (d *requestDecoder) topExtra(name string) {
	v := bytes.Clone(d.s.skip())
	if d.s.err != nil {
		return
	}
	if d.dupNames(name, v) {
		return
	}
	d.storeExtra(name, v)
}

// topExtraValue keeps an already-read member whole in Options.Extra: a tools
// list with a foreign tool, an unmodelled response_format or tool_choice.
func (d *requestDecoder) topExtraValue(name string, raw []byte) {
	if d.dupNames(name, raw) {
		return
	}
	d.storeExtra(name, raw)
}

func (d *requestDecoder) storeExtra(name string, raw []byte) {
	if d.opts.Extra == nil {
		d.opts.Extra = make(map[string]jsontext.Value)
	}
	d.opts.Extra[name] = raw
}

// dupNames refuses a raw value that repeats an object member name, at any
// depth. It would travel as it is, and the encoder refuses to write it; kept
// in a schema instead, it would reach the model with two values for one
// name. It reports whether it refused.
func (d *requestDecoder) dupNames(param string, raw []byte) bool {
	if jsonr.HasDuplicateNames(raw) {
		d.fail(param, "a value repeats an object member name, which cannot be passed through")
		return true
	}
	return false
}

// parseOptionalBool reads a boolean or null, reporting whether a value was
// present and whether the JSON had the right type.
func parseOptionalBool(raw []byte) (v, present, ok bool) {
	switch string(raw) {
	case "null":
		return false, false, true
	case "true":
		return true, true, true
	case "false":
		return false, true, true
	}
	return false, false, false
}

func (d *requestDecoder) optFloat(name string) *float64 {
	raw := d.s.skip()
	if d.s.err != nil || string(raw) == "null" {
		return nil
	}
	if c := raw[0]; c != '-' && (c < '0' || c > '9') {
		d.fail(name, name+" must be a number or null")
		return nil
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		d.fail(name, name+" must be a number or null")
		return nil
	}
	return &v
}

func (d *requestDecoder) optBool(name string) *bool {
	raw := d.s.skip()
	if d.s.err != nil {
		return nil
	}
	v, present, ok := parseOptionalBool(raw)
	if !ok {
		d.fail(name, name+" must be a boolean or null")
		return nil
	}
	if !present {
		return nil
	}
	return &v
}

func (d *requestDecoder) optInt(name string) (int64, bool) {
	raw := d.s.skip()
	if d.s.err != nil || string(raw) == "null" {
		return 0, false
	}
	for _, c := range raw {
		if c == '.' || c == 'e' || c == 'E' {
			d.fail(name, name+" must be an integer or null")
			return 0, false
		}
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		d.fail(name, name+" must be an integer or null")
		return 0, false
	}
	return n, true
}

func (d *requestDecoder) toolChoice() {
	raw := bytes.Clone(d.s.skip())
	if d.s.err != nil {
		return
	}
	var s scanner
	s.reset(raw)
	switch s.peek() {
	case 'n':
		s.skip()
		return // null: unset, like absent
	case '"':
		switch mode := s.str(""); mode {
		case ToolChoiceAuto:
			d.req.ToolChoice.Mode = fantasy.ToolAuto
		case ToolChoiceNone:
			d.req.ToolChoice.Mode = fantasy.ToolNone
		case ToolChoiceRequired:
			d.req.ToolChoice.Mode = fantasy.ToolRequired
		default:
			d.fail("tool_choice", "unknown tool_choice "+mode)
			return
		}
	case '{':
		var typ, name string
		var hasName bool
		for k := s.first(); k != nil; k = s.next() {
			switch string(k) {
			case "type":
				typ = s.str("")
			case "function":
				if s.peek() != '{' {
					s.skip()
					d.fail("tool_choice", "tool_choice.function must be an object")
					return
				}
				for k := s.first(); k != nil; k = s.next() {
					switch string(k) {
					case "name":
						name = s.str("")
						hasName = true
					default:
						s.skip()
						d.fail("tool_choice", "unknown tool_choice.function member")
						return
					}
				}
			default:
				s.skip()
				d.fail("tool_choice", "unknown tool_choice member "+string(k))
				return
			}
		}
		switch typ {
		case "function":
			if !hasName || name == "" {
				d.fail("tool_choice", "named tool_choice requires function.name")
				return
			}
			d.req.ToolChoice.Mode = fantasy.ToolNamed
			d.req.ToolChoice.Name = name
		case ToolChoiceAuto:
			d.req.ToolChoice.Mode = fantasy.ToolAuto
		case ToolChoiceNone:
			d.req.ToolChoice.Mode = fantasy.ToolNone
		case ToolChoiceRequired:
			d.req.ToolChoice.Mode = fantasy.ToolRequired
		default:
			d.fail("tool_choice", "unsupported tool_choice type "+typ)
			return
		}
	default:
		s.skip()
		d.fail("tool_choice", "tool_choice must be a string, object, or null")
		return
	}
	d.rawToolChoice, d.hasToolChoice = raw, true
}

func (d *requestDecoder) reasoningEffort() {
	raw := bytes.Clone(d.s.skip())
	var s scanner
	s.reset(raw)
	var e fantasy.Effort
	switch s.str("") {
	case "none":
		e = fantasy.EffortNone
	case "minimal":
		e = fantasy.EffortMinimal
	case "low":
		e = fantasy.EffortLow
	case "medium":
		e = fantasy.EffortMedium
	case "high":
		e = fantasy.EffortHigh
	case "xhigh":
		e = fantasy.EffortXHigh
	default:
		d.topExtraValue("reasoning_effort", raw)
		return
	}
	d.req.Reasoning = &fantasy.ReasoningConfig{Effort: e}
}

func (d *requestDecoder) responseFormat() {
	raw := bytes.Clone(d.s.skip())
	var s scanner
	s.reset(raw)
	var typ string
	var out fantasy.OutputSchema
	var strict *bool
	passthrough := false
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "type":
			typ = s.str("")
		case "json_schema":
			for k := s.first(); k != nil; k = s.next() {
				switch string(k) {
				case "name":
					out.Name = s.str("")
				case "schema":
					raw := s.skip()
					out.Schema = bytes.Clone(raw)
					if d.dupNames("response_format.json_schema.schema", raw) {
						return
					}
				case "strict":
					v, present, ok := parseOptionalBool(s.skip())
					if !ok {
						d.fail("response_format.json_schema.strict", "strict must be a boolean or null")
						return
					}
					strict = nil
					if present {
						strict = &v
					}
				case "description":
					s.skip()
					passthrough = true // OutputSchema has no description field.
				default:
					s.skip()
					passthrough = true
				}
			}
		default:
			s.skip()
			passthrough = true
		}
	}
	if typ != "json_schema" || len(out.Schema) == 0 {
		d.topExtraValue("response_format", raw)
		return
	}
	d.req.Output = &out
	d.opts.StrictOutput = strict
	if passthrough {
		d.topExtraValue("response_format", raw)
	}
}

func (d *requestDecoder) tools(raw []byte) {
	var s scanner
	s.reset(raw)
	if s.peek() != '[' {
		s.skip()
		d.fail("tools", "tools must be an array")
		return
	}
	i := 0
	for ok := s.firstElem(); ok; ok = s.nextElem() {
		where := "tools[" + strconv.Itoa(i) + "]"
		if s.peek() != '{' {
			s.skip()
			d.fail("tools", where+" must be an object")
			return
		}
		var typ string
		var spec fantasy.ToolSpec
		var functionRaw []byte
		for k := s.first(); k != nil; k = s.next() {
			switch string(k) {
			case "type":
				typ = s.str("")
			case "function":
				if s.peek() != '{' {
					s.skip()
					d.fail("tools", where+".function must be an object")
					return
				}
				functionRaw = bytes.Clone(s.skip())
			default:
				// Unknown outer members travel per tool in ToolSpec.Extra,
				// which refuses ambiguous keys as any passthrough does.
				name := string(k)
				v := bytes.Clone(s.skip())
				if s.err != nil || d.dupNames(name, v) {
					return
				}
				if spec.Extra == nil {
					spec.Extra = make(map[string]jsontext.Value)
				}
				spec.Extra[name] = v
			}
		}
		if typ != "" && typ != "function" {
			// A foreign tool type forces raw passthrough; function tools in
			// the same array still fill Request.Tools for introspection.
			d.foreignTools = true
			i++
			continue
		}
		if functionRaw == nil {
			d.fail("tools", where+" requires a function object")
			return
		}
		d.function(functionRaw, &spec, where)
		if d.err != nil {
			return
		}
		d.req.Tools = append(d.req.Tools, spec)
		i++
	}
}

func (d *requestDecoder) function(raw []byte, spec *fantasy.ToolSpec, where string) {
	var s scanner
	s.reset(raw)
	strictState := strictAbsent
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "name":
			spec.Name = s.str("")
		case "description":
			spec.Description = s.str("")
		case "parameters":
			switch s.peek() {
			case 'n':
				s.skip()
			case '{':
				raw := s.skip()
				spec.Schema = bytes.Clone(raw)
				if d.dupNames(where+".function.parameters", raw) {
					return
				}
			default:
				s.skip()
				d.fail("tools", where+".function.parameters must be an object")
				return
			}
		case "strict":
			v, present, ok := parseOptionalBool(s.skip())
			if !ok {
				d.fail("tools", where+".function.strict must be a boolean or null")
				return
			}
			if !present {
				strictState = strictNull
			} else if v {
				strictState = strictTrue
			} else {
				strictState = strictFalse
			}
		default:
			// No carrier for members inside function; dropped (see DecodeRequest).
			s.skip()
		}
	}
	if d.strictSeen {
		if d.strictState != strictState {
			d.mixedStrict = true
		}
	} else {
		d.strictSeen = true
		d.strictState = strictState
	}
	if spec.Name == "" {
		d.fail("tools", where+".function requires a non-empty name")
		return
	}
	if len(spec.Schema) == 0 {
		spec.Schema = jsontext.Value(`{"type":"object"}`)
	}
}
