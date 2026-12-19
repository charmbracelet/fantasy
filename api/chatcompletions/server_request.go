package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"strconv"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// DecodeRequest decodes an OpenAI Chat Completions request. Unknown
// top-level members are retained in Request.Extra. A top-level member that
// appears twice is rejected with ErrInvalidRequest naming it, never merged:
// two messages arrays would become two turns, and two temperatures would
// silently keep the last.
//
// System and developer messages both become Request.System, in order,
// hoisted ahead of Request.Messages; developer is not distinguished on
// replay. System and developer content must be text. Known message members
// that fantasy.Message cannot carry (name, refusal, annotations,
// function_call) are rejected with ErrInvalidRequest rather than silently
// dropped, so a gateway never forwards a falsified history. reasoning_details
// decode to Reasoning parts and replay as reasoning_content: their wire
// shape is the one admitted loss. Unknown message and content-part members
// are dropped. File, audio, unknown content parts and unknown assistant
// calls become producer-scoped Provider parts.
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
func DecodeRequest(body []byte) (*fantasy.Request, error) {
	d := requestDecoder{opts: &Options{}}
	d.req = &fantasy.Request{}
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
	return d.req, nil
}

type requestDecoder struct {
	s    scanner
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
			d.opts.ParallelToolCalls = d.optBool("parallel_tool_calls")
		case "stream", "stream_options":
			d.topExtra(name)
		case "reasoning_effort":
			d.reasoningEffort()
		case "response_format":
			d.responseFormat()
		default:
			d.topExtra(name)
		}
	}
}

func (d *requestDecoder) topExtra(name string) {
	v := d.s.skip()
	if d.s.err != nil {
		return
	}
	if jsonr.HasDuplicateNames(v) {
		d.fail(name, "a value repeats an object member name, which cannot be passed through")
		return
	}
	if d.req.Extra == nil {
		d.req.Extra = make(map[string]jsontext.Value)
	}
	d.req.Extra[name] = bytes.Clone(v)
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

func (d *requestDecoder) messages() {
	s := &d.s
	if s.peek() != '[' {
		s.skip()
		d.fail("messages", "messages must be an array")
		return
	}
	i := 0
	for ok := s.firstElem(); ok; ok = s.nextElem() {
		d.message(i)
		i++
	}
}

func (d *requestDecoder) message(index int) {
	s := &d.s
	where := "messages[" + strconv.Itoa(index) + "]"
	if s.peek() != '{' {
		s.skip()
		d.fail(where, "message must be an object")
		return
	}
	var role string
	var content serverContent
	var hasContent bool
	var reasoning string
	var details []fantasy.Part
	var calls []fantasy.Part
	var callID string
	var hasReasoning, hasToolCalls, hasToolCallID bool
	var badMember string
	for k := s.first(); k != nil; k = s.next() {
		name := string(k)
		switch name {
		case "role":
			role = s.str("")
		case "content":
			hasContent = true
			d.content(&content, where+".content")
		case "reasoning_content":
			hasReasoning = true
			reasoning = s.str("")
		case "reasoning_details":
			details = d.reasoningDetails(where + ".reasoning_details")
		case "tool_calls":
			hasToolCalls = true
			calls = d.assistantCalls(where+".tool_calls", d.req.Model)
		case "tool_call_id":
			hasToolCallID = true
			callID = s.str("")
		case "name", "refusal", "annotations", "function_call":
			s.skip()
			if badMember == "" {
				badMember = name
			}
		default:
			s.skip() // fantasy.Message has no Extra; see DecodeRequest.
		}
	}
	if badMember != "" {
		d.fail(where+"."+badMember, role+" message member "+badMember+" cannot be represented")
		return
	}
	if serverContentHasType(content, PartRefusal) {
		d.fail(where+".content", role+" message refusal content cannot be represented")
		return
	}
	switch role {
	case RoleAssistant:
		if hasToolCallID {
			d.fail(where+".tool_call_id", "assistant message member tool_call_id cannot be represented")
			return
		}
	case RoleSystem, RoleDeveloper, RoleUser, RoleTool:
		if hasReasoning {
			d.fail(where+".reasoning_content", role+" message member reasoning_content is only valid on assistant messages")
			return
		}
		if hasToolCalls {
			d.fail(where+".tool_calls", role+" message member tool_calls is only valid on assistant messages")
			return
		}
	}
	producer := fantasy.ProducerOf(API, d.req.Model)
	switch role {
	case RoleSystem, RoleDeveloper:
		if !hasContent || serverContentEmpty(content) {
			d.fail(where+".content", role+" message content must not be empty")
			return
		}
		parts := contentParts(content)
		for _, p := range parts {
			if p.Kind != fantasy.PartText {
				d.fail(where+".content", role+" message content can only hold text")
				return
			}
		}
		d.req.System = append(d.req.System, parts...)
	case RoleUser:
		if !hasContent || serverContentEmpty(content) {
			d.fail(where+".content", role+" message content must not be empty")
			return
		}
		d.req.Messages = append(d.req.Messages, fantasy.Message{Role: fantasy.RoleUser, Parts: contentParts(content)})
	case RoleAssistant:
		hasOther := reasoning != "" || len(details) > 0 || len(calls) > 0
		if hasContent {
			for _, p := range contentParts(content) {
				if p.Kind != fantasy.PartText {
					d.fail(where+".content", "assistant message content can only hold text")
					return
				}
			}
		}
		if serverContentEmpty(content) && !hasOther {
			d.fail(where+".content", "assistant message requires content, reasoning, or tool calls")
			return
		}
		var parts []fantasy.Part
		if hasContent && !serverContentEmpty(content) {
			parts = append(parts, contentParts(content)...)
		}
		if reasoning != "" {
			parts = append(parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: reasoning, Producer: producer}})
		}
		parts = append(parts, details...)
		parts = append(parts, calls...)
		d.req.Messages = append(d.req.Messages, fantasy.Message{Role: fantasy.RoleAssistant, Parts: parts})
	case RoleTool:
		if callID == "" {
			d.fail(where+".tool_call_id", "tool message requires tool_call_id")
			return
		}
		if !hasContent || serverContentEmpty(content) {
			// Some clients send content:null on a tool message; fantasy has
			// no empty tool result, so reject it and let the gateway answer 400.
			d.fail(where+".content", "tool message content must not be empty")
			return
		}
		parts := contentParts(content)
		for i := range parts {
			if parts[i].Kind != fantasy.PartText {
				d.fail(where+".content", "tool results can only contain text")
				return
			}
		}
		d.req.Messages = append(d.req.Messages, fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: callID, Parts: parts})}})
	default:
		s.fail(errSyntax)
		d.fail(where+".role", "unknown message role "+role)
	}
}

func (d *requestDecoder) assistantCalls(where, model string) []fantasy.Part {
	s := &d.s
	if s.peek() != '[' {
		s.skip()
		d.fail(where, "tool_calls must be an array")
		return nil
	}
	var out []fantasy.Part
	i := 0
	for ok := s.firstElem(); ok; ok = s.nextElem() {
		at := where + "[" + strconv.Itoa(i) + "]"
		raw := bytes.Clone(s.skip())
		p := decodeAssistantCall(raw, at, model, d.fail)
		if p != nil {
			out = append(out, *p)
		}
		i++
	}
	return out
}

func decodeAssistantCall(raw []byte, where, model string, fail func(string, string)) *fantasy.Part {
	var s scanner
	s.reset(raw)
	if s.peek() != '{' {
		fail(where, "tool call must be an object")
		return nil
	}
	var id, typ, name, args string
	var function bool
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "id":
			id = s.str("")
		case "type":
			typ = s.str("")
		case "function":
			function = true
			if s.peek() != '{' {
				s.skip()
				fail(where+".function", "function must be an object")
				return nil
			}
			for k := s.first(); k != nil; k = s.next() {
				switch string(k) {
				case "name":
					name = s.str("")
				case "arguments":
					if s.peek() != '"' {
						s.skip()
						fail(where, "function arguments must be a string")
						return nil
					}
					args = s.str("")
				default:
					s.skip()
				}
			}
		default:
			s.skip()
		}
	}
	if typ != "" && typ != "function" {
		return &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.Provider{Producer: fantasy.ProducerOf(API, model), Type: typ, Data: raw}}
	}
	if !function || id == "" || name == "" {
		fail(where, "function tool call requires id, type function, function name, and arguments")
		return nil
	}
	in, bad := normalizeToolInput(args)
	return &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: name, Input: in, Invalid: bad}}
}

func (d *requestDecoder) reasoningDetails(where string) []fantasy.Part {
	s := &d.s
	if s.peek() != '[' {
		s.skip()
		d.fail(where, "reasoning_details must be an array")
		return nil
	}
	var out []fantasy.Part
	for ok := s.firstElem(); ok; ok = s.nextElem() {
		var r fantasy.Reasoning
		r.Producer = fantasy.ProducerOf(API, d.req.Model)
		var typ, text, summary, data, signature string
		for k := s.first(); k != nil; k = s.next() {
			switch string(k) {
			case "type":
				typ = s.str("")
			case "id":
				r.ID = s.str("")
			case "text":
				text = s.str("")
			case "summary":
				summary = s.str("")
			case "data":
				data = s.str("")
			case "signature":
				signature = s.str("")
			default:
				s.skip()
			}
		}
		switch typ {
		case "reasoning.summary":
			r.Text = summary
		case "reasoning.encrypted":
			r.Encrypted = []byte(data)
		default:
			r.Text = text
			r.Signature = []byte(signature)
		}
		out = append(out, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &r})
	}
	return out
}

func (d *requestDecoder) stop() {
	s := &d.s
	switch s.peek() {
	case 'n':
		s.skip()
		return
	case '"':
		d.req.Stop = []string{s.str("")}
		return
	case '[':
	default:
		s.skip()
		d.fail("stop", "stop must be a string, an array of strings, or null")
		return
	}
	for ok := s.firstElem(); ok; ok = s.nextElem() {
		if s.peek() != '"' {
			s.skip()
			d.fail("stop", "stop elements must be strings")
			return
		}
		d.req.Stop = append(d.req.Stop, s.str(""))
	}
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

func (d *requestDecoder) topExtraValue(name string, raw []byte) {
	if d.req.Extra == nil {
		d.req.Extra = make(map[string]jsontext.Value)
	}
	d.req.Extra[name] = raw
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
					out.Schema = bytes.Clone(s.skip())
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
				// Unknown outer members travel per tool in ToolSpec.Extra.
				v := bytes.Clone(s.skip())
				if spec.Extra == nil {
					spec.Extra = make(map[string]jsontext.Value)
				}
				spec.Extra[string(k)] = v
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
				spec.Schema = bytes.Clone(s.skip())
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
