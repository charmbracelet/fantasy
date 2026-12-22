package chatcompletions

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm.land/fantasy/v2"
)

// Message decoding: the messages array, its content and the assistant's
// tool calls and reasoning details. DecodeRequest stamps the producer on
// every reasoning and provider part once the model is known, so none is
// stamped here.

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
	var reasoning, reasoningAlias string
	var details []fantasy.Part
	var calls []fantasy.Part
	var callID string
	var hasReasoning, hasReasoningAlias, hasToolCalls, hasToolCallID bool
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
		case "reasoning":
			// Alias for reasoning_content used by Kimi, Moonshot,
			// OpenRouter and DeepSeek clients. When both are present,
			// reasoning_content wins below.
			hasReasoningAlias = true
			reasoningAlias = s.str("")
		case "reasoning_details":
			details = d.reasoningDetails(where + ".reasoning_details")
		case "tool_calls":
			hasToolCalls = true
			calls = d.assistantCalls(where + ".tool_calls")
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
		if hasReasoningAlias {
			d.fail(where+".reasoning", role+" message member reasoning is only valid on assistant messages")
			return
		}
		if hasToolCalls {
			d.fail(where+".tool_calls", role+" message member tool_calls is only valid on assistant messages")
			return
		}
	}
	switch role {
	case RoleSystem, RoleDeveloper:
		if d.emptyContent(hasContent, content, where, role) {
			return
		}
		parts := d.textContent(content, where, role+" message content can only hold text")
		if d.err != nil {
			return
		}
		d.req.System = append(d.req.System, parts...)
	case RoleUser:
		if d.emptyContent(hasContent, content, where, role) {
			return
		}
		d.req.Messages = append(d.req.Messages, fantasy.Message{Role: fantasy.RoleUser, Parts: contentParts(content)})
	case RoleAssistant:
		if reasoning == "" {
			reasoning = reasoningAlias
		}
		hasOther := reasoning != "" || len(details) > 0 || len(calls) > 0
		if hasContent {
			d.textContent(content, where, "assistant message content can only hold text")
			if d.err != nil {
				return
			}
		}
		empty := serverContentEmpty(content)
		if empty && !hasOther {
			d.fail(where+".content", "assistant message requires content, reasoning, or tool calls")
			return
		}
		var parts []fantasy.Part
		if hasContent && !empty {
			parts = append(parts, contentParts(content)...)
		}
		if reasoning != "" {
			parts = append(parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: reasoning}})
		}
		parts = append(parts, details...)
		parts = append(parts, calls...)
		d.req.Messages = append(d.req.Messages, fantasy.Message{Role: fantasy.RoleAssistant, Parts: parts})
	case RoleTool:
		if callID == "" {
			d.fail(where+".tool_call_id", "tool message requires tool_call_id")
			return
		}
		if !hasContent || content.Null {
			d.fail(where+".content", "tool message requires content, empty when the tool returned nothing")
			return
		}
		parts := d.textContent(content, where, "tool results can only contain text")
		if d.err != nil {
			return
		}
		if serverContentEmpty(content) {
			parts = nil
		}
		d.req.Messages = append(d.req.Messages, fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: callID, Parts: parts})}})
	default:
		s.fail(errSyntax)
		d.fail(where+".role", "unknown message role "+role)
	}
}

// emptyContent reports a message whose content carries nothing: fantasy has
// no empty part to hold it, so a gateway answers 400 rather than forwarding a
// turn the model would read as blank.
func (d *requestDecoder) emptyContent(hasContent bool, c serverContent, where, role string) bool {
	if hasContent && !serverContentEmpty(c) {
		return false
	}
	d.fail(where+".content", role+" message content must not be empty")
	return true
}

// textContent is content's parts when every one is text; otherwise it fails
// at where.content with msg, since the role has no other content shape.
func (d *requestDecoder) textContent(c serverContent, where, msg string) []fantasy.Part {
	parts := contentParts(c)
	for _, p := range parts {
		if p.Kind != fantasy.PartText {
			d.fail(where+".content", msg)
			return nil
		}
	}
	return parts
}

func (d *requestDecoder) assistantCalls(where string) []fantasy.Part {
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
		p := decodeAssistantCall(raw, at, d.fail)
		if p != nil {
			out = append(out, *p)
		}
		i++
	}
	return out
}

func decodeAssistantCall(raw []byte, where string, fail func(string, string)) *fantasy.Part {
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
		return &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Type: typ, Data: raw}}
	}
	if !function || id == "" || name == "" {
		fail(where, "function tool call requires id, type function, function name, and arguments")
		return nil
	}
	in, bad := normalizeToolInput(args, false)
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

// Server-direction content decoding. fantasy.File.Detail carries OpenAI
// image_url.detail; filePart above maps it back out.
type serverContent struct {
	Text  string
	Parts []fantasy.Part
	Null  bool
}

// serverContentEmpty reports whether content carries no text at all (null,
// "", [] or an array of empty text parts).
func serverContentEmpty(c serverContent) bool {
	if c.Parts == nil {
		return c.Text == ""
	}
	for _, p := range c.Parts {
		if p.Kind != fantasy.PartText || p.Text != "" {
			return false
		}
	}
	return true
}

func serverContentHasType(c serverContent, typ string) bool {
	for _, p := range c.Parts {
		if p.Kind == fantasy.PartProvider && p.Provider != nil && p.Provider.Type == typ {
			return true
		}
	}
	return false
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
		dst.Null = true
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
	var file *fantasy.File
	for k := sub.first(); k != nil; k = sub.next() {
		switch string(k) {
		case "type":
			typ = sub.str("")
		case "text":
			text = sub.str("")
		case "image_url":
			image = &ImageURL{}
			for k := sub.first(); k != nil; k = sub.next() {
				switch string(k) {
				case "url":
					image.URL = sub.str("")
				case "detail":
					image.Detail = sub.str("")
				default:
					sub.skip()
				}
			}
		case "file":
			file = decodeFile(sub.skip())
		default:
			sub.skip()
		}
	}
	if sub.err != nil {
		d.fail(where, "invalid content part")
		return
	}
	if typ == PartFile && file != nil {
		c.Parts = append(c.Parts, fantasy.Part{Kind: fantasy.PartFile, File: file})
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
		f.Detail = image.Detail
		c.Parts = append(c.Parts, fantasy.Part{Kind: fantasy.PartFile, File: f})
	default:
		c.Parts = append(c.Parts, fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Type: typ, Data: raw}})
	}
}

// decodeFile reads the file member of a file part, or returns nil for one
// that is not inline data this package could send back: a file_id, a URL, a
// member it does not know, a text file that is not UTF-8. A null member is an
// absent one.
func decodeFile(raw []byte) *fantasy.File {
	var s scanner
	s.reset(raw)
	if s.peek() != '{' {
		return nil
	}
	var name, uri string
	for k := s.first(); k != nil; k = s.next() {
		member := string(k)
		switch s.peek() {
		case 'n':
			s.skip()
			continue
		case '"':
		default:
			return nil
		}
		switch member {
		case "filename":
			name = s.str("")
		case "file_data":
			uri = s.str("")
		default:
			return nil
		}
	}
	uri, inline := strings.CutPrefix(uri, "data:")
	meta, data, ok := strings.Cut(uri, ",")
	meta, encoded := strings.CutSuffix(meta, ";base64")
	if s.err != nil || !inline || !ok || !encoded {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(b) == 0 {
		return nil
	}
	// Parameters go: the media type is what every API picks a shape by.
	mt, _, _ := strings.Cut(meta, ";")
	f := &fantasy.File{Name: name, MediaType: strings.ToLower(strings.TrimSpace(mt)), Data: b}
	if typ, sub, _ := strings.Cut(f.MediaType, "/"); typ == "" || sub == "" {
		return nil
	}
	if !sendable(f) {
		return nil
	}
	// A text file goes out as a JSON string, which would replace what is
	// not UTF-8.
	if strings.HasPrefix(f.MediaType, "text/") && !utf8.Valid(b) {
		return nil
	}
	return f
}

func decodeImage(raw string) (*fantasy.File, error) {
	if !strings.HasPrefix(raw, "data:") {
		return &fantasy.File{MediaType: "image/*", URL: raw}, nil
	}
	meta, data, ok := strings.Cut(raw[5:], ",")
	mt := strings.TrimSuffix(meta, ";base64")
	// A media type with an empty type or subtype ("/", "image/", "text/"),
	// or one image_url cannot carry back out as an image, parses here but
	// no content part can replay it: refuse it at the edge so a gateway
	// answers 400 instead of decoding a request it cannot forward.
	t, sub, found := strings.Cut(mt, "/")
	if !ok || !strings.HasSuffix(meta, ";base64") || !found || t == "" || sub == "" || !strings.HasPrefix(mt, "image/") {
		return nil, strconv.ErrSyntax
	}
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, err
	}
	return &fantasy.File{MediaType: strings.TrimSuffix(meta, ";base64"), Data: b}, nil
}
