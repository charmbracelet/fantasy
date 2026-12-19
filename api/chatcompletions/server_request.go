package chatcompletions

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
)

// DecodeRequest decodes an OpenAI Chat Completions request. Unknown
// top-level members are retained in Request.Extra. A non-function tool or
// response format is also retained there, under its wire name, because the
// neutral request has no corresponding declaration. Unknown message and
// content-part members cannot be represented by fantasy.Message; apart from
// reasoning_details they are dropped. File, audio, unknown content parts and
// unknown assistant calls become producer-scoped Provider parts.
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
	if d.opts.StrictTools == nil {
		d.opts.StrictTools = d.toolsStrict
	} else if d.toolsStrict != nil && *d.opts.StrictTools != *d.toolsStrict {
		d.passthroughTools = true
	}
	if d.passthroughTools {
		d.topExtraValue("tools", bytes.Clone(d.rawTools))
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
	// Raw passthrough covers declarations the neutral tools cannot express,
	// including non-function tools, unknown members and mixed strictness.
	rawTools         jsontext.Value
	passthroughTools bool
	toolsStrict      *bool
}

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
			v := s.float()
			d.req.Temperature = &v
		case "top_p":
			v := s.float()
			d.req.TopP = &v
		case "max_tokens":
			d.req.MaxTokens = int(s.int())
		case "max_completion_tokens":
			d.req.MaxTokens = int(s.int())
			d.opts.MaxCompletionTokens = true
		case "stop":
			d.stop()
		case "parallel_tool_calls":
			v := d.boolean()
			d.opts.ParallelToolCalls = &v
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
	if d.req.Extra == nil {
		d.req.Extra = make(map[string]jsontext.Value)
	}
	d.req.Extra[name] = bytes.Clone(v)
}

func (d *requestDecoder) boolean() bool {
	s := &d.s
	v := s.peek() == 't'
	s.skip()
	return v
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
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "role":
			role = s.str("")
		case "content":
			hasContent = true
			d.content(&content, where+".content")
		case "reasoning_content":
			reasoning = s.str("")
		case "reasoning_details":
			details = d.reasoningDetails(where + ".reasoning_details")
		case "tool_calls":
			calls = d.assistantCalls(where+".tool_calls", d.req.Model)
		case "tool_call_id":
			callID = s.str("")
		default:
			s.skip() // fantasy.Message has no Extra; see DecodeRequest.
		}
	}
	producer := fantasy.ProducerOf(API, d.req.Model)
	switch role {
	case RoleSystem, RoleDeveloper:
		for _, p := range contentParts(content) {
			if p.Kind == fantasy.PartText {
				d.req.System = append(d.req.System, p)
			}
		}
	case RoleUser:
		d.req.Messages = append(d.req.Messages, fantasy.Message{Role: fantasy.RoleUser, Parts: contentParts(content)})
	case RoleAssistant:
		var parts []fantasy.Part
		if hasContent {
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

type serverContent struct {
	Text  string
	Parts []fantasy.Part
}

func contentParts(c serverContent) []fantasy.Part {
	if c.Parts == nil {
		return []fantasy.Part{fantasy.TextPart(c.Text)}
	}
	out := make([]fantasy.Part, len(c.Parts))
	copy(out, c.Parts)
	return out
}

func (d *requestDecoder) content(dst *serverContent, where string) {
	s := &d.s
	switch s.peek() {
	case 'n':
		s.skip()
		dst.Parts = nil
	case '"':
		dst.Text = s.str("")
	case '[':
		dst.Parts = []fantasy.Part{}
		i := 0
		for ok := s.firstElem(); ok; ok = s.nextElem() {
			d.contentPart(dst, where+"["+strconv.Itoa(i)+"]")
			i++
		}
	default:
		s.skip()
		d.fail(where, "content must be a string, null, or an array")
	}
}

func (d *requestDecoder) contentPart(c *serverContent, where string) {
	s := &d.s
	raw := bytes.Clone(s.skip())
	if s.err != nil {
		return
	}
	var sub scanner
	sub.reset(raw)
	var typ, text string
	var image *ImageURL
	for k := sub.first(); k != nil; k = sub.next() {
		switch string(k) {
		case "type":
			typ = sub.str("")
		case "text":
			text = sub.str("")
		case "image_url":
			image = &ImageURL{}
			for k := sub.first(); k != nil; k = sub.next() {
				if string(k) == "url" {
					image.URL = sub.str("")
				} else {
					sub.skip()
				}
			}
		default:
			sub.skip()
		}
	}
	if sub.err != nil {
		d.fail(where, "invalid content part")
		return
	}
	switch typ {
	case PartText, "":
		c.Parts = append(c.Parts, fantasy.TextPart(text))
	case PartImageURL:
		if image == nil || image.URL == "" {
			d.fail(where, "image_url part requires image_url.url")
			return
		}
		f, err := decodeImage(image.URL)
		if err != nil {
			d.fail(where, err.Error())
			return
		}
		c.Parts = append(c.Parts, fantasy.FilePart(f.MediaType, f.Data))
		c.Parts[len(c.Parts)-1].File.URL = f.URL
	default:
		c.Parts = append(c.Parts, fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.Provider{Producer: fantasy.ProducerOf(API, d.req.Model), Type: typ, Data: raw}})
	}
}

func decodeImage(raw string) (*fantasy.File, error) {
	if !strings.HasPrefix(raw, "data:") {
		return &fantasy.File{URL: raw}, nil
	}
	meta, data, ok := strings.Cut(raw[5:], ",")
	mt := strings.TrimSuffix(meta, ";base64")
	// A media type with an empty type or subtype ("/", "image/", "text/")
	// parses here but no content part can carry it out again, so refuse it
	// at the edge: a gateway should answer 400, not decode a request it
	// cannot forward.
	t, sub, found := strings.Cut(mt, "/")
	if !ok || !strings.HasSuffix(meta, ";base64") || !found || t == "" || sub == "" {
		return nil, strconv.ErrSyntax
	}
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, err
	}
	return &fantasy.File{MediaType: strings.TrimSuffix(meta, ";base64"), Data: b}, nil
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
	if s.peek() == '"' {
		d.req.Stop = []string{s.str("")}
		return
	}
	for ok := s.firstElem(); ok; ok = s.nextElem() {
		d.req.Stop = append(d.req.Stop, s.str(""))
	}
}

func (d *requestDecoder) toolChoice() {
	s := &d.s
	if s.peek() == '"' {
		d.req.ToolChoice.Mode = toolChoiceMode(s.str(""))
		return
	}
	var typ string
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "type":
			typ = s.str("")
		case "function":
			for k := s.first(); k != nil; k = s.next() {
				if string(k) == "name" {
					d.req.ToolChoice.Name = s.str("")
				} else {
					s.skip()
				}
			}
		default:
			s.skip()
		}
	}
	if d.req.ToolChoice.Name != "" && (typ == "" || typ == "function") {
		d.req.ToolChoice.Mode = fantasy.ToolNamed
	} else {
		d.req.ToolChoice.Mode = toolChoiceMode(typ)
	}
}

func toolChoiceMode(s string) fantasy.ToolChoiceMode {
	switch s {
	case ToolChoiceNone:
		return fantasy.ToolNone
	case ToolChoiceRequired:
		return fantasy.ToolRequired
	case ToolChoiceAuto:
		return fantasy.ToolAuto
	case "function":
		return fantasy.ToolNamed
	default:
		return fantasy.ToolAuto
	}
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
					v := s.peek() == 't'
					s.skip()
					strict = &v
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
	d.opts.StrictTools = strict
	if passthrough {
		d.topExtraValue("response_format", raw)
	}
}

func (d *requestDecoder) tools(raw []byte) {
	var s scanner
	s.reset(raw)
	if s.peek() != '[' {
		d.fail("tools", "tools must be an array")
		return
	}
	i := 0
	for ok := s.firstElem(); ok; ok = s.nextElem() {
		where := "tools[" + strconv.Itoa(i) + "]"
		var typ string
		var spec fantasy.ToolSpec
		var functionRaw []byte
		for k := s.first(); k != nil; k = s.next() {
			switch string(k) {
			case "type":
				typ = s.str("")
			case "function":
				functionRaw = bytes.Clone(s.skip())
				d.function(functionRaw, &spec, where)
			default:
				s.skip()
				d.passthroughTools = true
			}
		}
		if typ != "" && typ != "function" {
			d.passthroughTools = true
		} else {
			d.req.Tools = append(d.req.Tools, spec)
		}
		i++
	}
}

func (d *requestDecoder) function(raw []byte, spec *fantasy.ToolSpec, where string) {
	var s scanner
	s.reset(raw)
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "name":
			spec.Name = s.str("")
		case "description":
			spec.Description = s.str("")
		case "parameters":
			spec.Schema = bytes.Clone(s.skip())
		case "strict":
			// The common all-tools setting is recovered from the first
			// declaration. Non-uniform declarations are handled after decode
			// by retaining the raw tools array rather than guessing.
			v := s.peek() == 't'
			s.skip()
			if d.toolsStrict == nil {
				d.toolsStrict = &v
			} else if *d.toolsStrict != v {
				d.passthroughTools = true
			}
		default:
			s.skip()
			d.passthroughTools = true
		}
	}
	if spec.Name == "" || len(spec.Schema) == 0 {
		d.fail(where+".function", "function tool requires name and parameters")
	}
}
