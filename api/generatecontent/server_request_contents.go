package generatecontent

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// readContents maps contents: one message per Content.
func (d *requestDecoder) readContents(v jsontext.Value) {
	d.req.Messages = d.req.Messages[:0] // a repeated member: the last wins
	if v.Kind() != '[' {
		d.fail("contents", "contents must be an array")
		return
	}
	n := 0
	d.list("contents", v, func(where string, e jsontext.Value) {
		var role string
		var parts jsontext.Value
		haveParts := false
		d.with(where, e, func(name string) {
			switch name {
			case "role":
				role = d.str()
			case "parts":
				parts, haveParts = d.raw(), true
			default:
				d.raw()
				d.fail(d.at, "content member "+name+" cannot be represented")
			}
		})
		if d.err != nil {
			return
		}
		m := fantasy.Message{Role: fantasy.RoleUser}
		switch role {
		case RoleUser:
		case RoleModel:
			m.Role = fantasy.RoleAssistant
		default:
			d.fail(where+".role", "role must be user or model")
			return
		}
		if !haveParts || parts.Kind() != '[' || len(parts) <= 2 {
			d.fail(where+".parts", "parts must be an array with at least one part")
			return
		}
		d.list(where+".parts", parts, func(pw string, p jsontext.Value) { d.part(pw, p, &m) })
		if d.err != nil {
			return
		}
		// A content that maps to no part would vanish on replay.
		if len(m.Parts) == 0 {
			d.fail(where, "the content holds no part that can be replayed")
			return
		}
		d.req.Messages = append(d.req.Messages, m)
		n++
	})
	if d.err == nil && n == 0 {
		d.fail("contents", "contents must not be empty")
	}
}

// readPart maps one part of a message, appending what it becomes to
// m.Parts; a part that carries nothing appends nothing.
func (d *requestDecoder) part(where string, v jsontext.Value, m *fantasy.Message) {
	var (
		text    string
		thought bool
		sig     []byte
		n       int
		data    = map[string]jsontext.Value{} // the data members, those set and not null
		other   map[string]jsontext.Value     // members this package does not model
	)
	d.with(where, v, func(name string) {
		n++
		switch name {
		case "text":
			text = d.str()
		case "thought":
			thought, _ = d.boolean(d.at)
		case "thoughtSignature":
			var err error
			if sig, err = readBytes(d.dec, &d.s); err != nil {
				d.fail(d.at, "thoughtSignature must be base64")
			}
		case "inlineData", "fileData", "functionCall", "functionResponse":
			if r := d.raw(); r.Kind() != 'n' {
				data[name] = r
			}
		default:
			r := d.raw()
			if other == nil {
				other = map[string]jsontext.Value{}
			}
			other[name] = r
		}
	})
	if d.err != nil {
		return
	}
	if n == 0 {
		d.fail(where, "a part has no member")
		return
	}
	assistant := m.Role == fantasy.RoleAssistant
	// As the client's Part.isText: no data member, and nothing else unless
	// there is text.
	if len(data) == 0 && (len(other) == 0 || text != "") {
		d.textPart(where, text, thought, sig, other, assistant, m)
		return
	}
	if len(data) > 1 {
		d.fail(where, "a part holds more than one data member")
		return
	}
	whole := assistant && data["functionResponse"] != nil
	// A part with a data member is written from what fantasy models of
	// it, and a function response in a model turn is kept whole as a
	// provider part, whatever else the part holds. In every other case
	// the text beside the data member would be dropped (the client's
	// Part.isText: text beside a data member is not a text part), and so
	// would an unmodeled member beside it.
	if len(data) > 0 && !whole {
		if text != "" {
			d.fail(where+".text", "a part holds text or a data member, not both")
			return
		}
		for name, v := range other {
			if v.Kind() != 'n' {
				d.fail(where+"."+name, "member "+name+" beside a data member cannot be represented")
				return
			}
		}
	}
	if thought {
		d.fail(where+".thought", "thought is only meaningful on a text part")
		return
	}
	switch {
	case data["functionCall"] != nil:
		d.functionCall(where, data["functionCall"], sig, assistant, m)
	case data["functionResponse"] != nil && !assistant:
		d.functionResponse(where, data["functionResponse"], sig, m)
	case data["inlineData"] != nil || data["fileData"] != nil:
		d.filePart(where, data, sig, assistant, m)
	default:
		d.providerPart(where, v, other, data["functionResponse"] != nil, assistant, m)
	}
}

// textPart maps a text part: plain text, or a thought (a reasoning part)
// when thought is set; a signature before the text is a reasoning part
// of its own.
func (d *requestDecoder) textPart(where, text string, thought bool, sig []byte, other map[string]jsontext.Value, assistant bool, m *fantasy.Message) {
	for name, v := range other {
		if v.Kind() != 'n' {
			d.fail(where+"."+name, "member "+name+" on a text part cannot be represented")
		}
	}
	if d.err != nil {
		return
	}
	if thought {
		if !assistant {
			d.fail(where+".thought", "a thought belongs in a model turn")
			return
		}
		// An empty thought carries nothing.
		if text != "" || len(sig) > 0 {
			m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: text, Signature: sig, Producer: decodedProducer}})
		}
		return
	}
	if len(sig) > 0 {
		if !assistant {
			d.fail(where+".thoughtSignature", "a thought signature on a user part cannot be replayed")
			return
		}
		m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: sig, Producer: decodedProducer}})
	}
	if text != "" {
		m.Parts = append(m.Parts, fantasy.TextPart(text))
	}
}

// functionCall maps a function call; a signature on the part rides before
// it. The arguments are kept raw, so they must not repeat a member name.
func (d *requestDecoder) functionCall(where string, v jsontext.Value, sig []byte, assistant bool, m *fantasy.Message) {
	if !assistant {
		d.fail(where+".functionCall", "a function call belongs in a model turn")
		return
	}
	if len(sig) > 0 {
		m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: sig, Producer: decodedProducer}})
	}
	var call fantasy.ToolCall
	call.Input = jsontext.Value("{}")
	d.with(where+".functionCall", v, func(name string) {
		switch name {
		case "name":
			call.Name = d.str()
		case "id":
			call.ID = d.str()
			call.ItemID = call.ID
		case "args":
			if r := d.raw(); r.Kind() != 'n' {
				if jsonr.HasDuplicateNames(r) {
					d.err = repeatedNames(d.at)
					return
				}
				call.Input = r
			}
		default:
			if r := d.raw(); r.Kind() != 'n' {
				d.fail(d.at, "functionCall member "+name+" cannot be represented")
			}
		}
	})
	if d.err != nil {
		return
	}
	if call.Name == "" {
		d.fail(where+".functionCall.name", "a function call requires a name")
		return
	}
	if call.Input.Kind() != '{' {
		d.fail(where+".functionCall.args", "function call arguments must be an object")
		return
	}
	m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &call})
}

// functionResponse maps a function response to a tool result. A result is
// {"output": text} or {"error": text}; anything else has no carrier in
// fantasy and is refused.
func (d *requestDecoder) functionResponse(where string, v jsontext.Value, sig []byte, m *fantasy.Message) {
	if len(sig) > 0 {
		d.fail(where+".thoughtSignature", "a thought signature on a function response cannot be replayed")
		return
	}
	var res fantasy.ToolResult
	var response jsontext.Value
	haveResponse := false
	d.with(where+".functionResponse", v, func(name string) {
		switch name {
		case "name":
			res.Name = d.str()
		case "id":
			res.CallID = d.str()
		case "response":
			if r := d.raw(); r.Kind() != 'n' {
				response, haveResponse = r, true
			}
		default:
			if r := d.raw(); r.Kind() != 'n' {
				d.fail(d.at, "functionResponse member "+name+" cannot be represented")
			}
		}
	})
	if d.err != nil {
		return
	}
	if res.Name == "" {
		d.fail(where+".functionResponse.name", "a function response requires a name")
		return
	}
	if haveResponse {
		if response.Kind() != '{' {
			d.fail(where+".functionResponse.response", "function response must be an object")
			return
		}
		var text string
		isErr, have := false, false
		d.with(where+".functionResponse.response", response, func(name string) {
			r := d.raw()
			switch name {
			case "output", "error":
				if have {
					d.fail(d.at, "a function response holds output or error, not both")
					return
				}
				have, isErr = true, name == "error"
				if r.Kind() == '"' {
					text = unquote(r)
				} else {
					d.fail(d.at, "function response "+name+" must be a string: a structured result has no carrier")
				}
			default:
				if r.Kind() != 'n' {
					d.fail(d.at, "function response member "+name+" cannot be represented")
				}
			}
		})
		if d.err != nil {
			return
		}
		if have {
			res.Parts = []fantasy.Part{fantasy.TextPart(text)}
			res.IsError = isErr
		}
	}
	m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartToolResult, ToolResult: &res})
}

// filePart maps inline media or a file reference; a signature on the part
// rides before it.
func (d *requestDecoder) filePart(where string, data map[string]jsontext.Value, sig []byte, assistant bool, m *fantasy.Message) {
	if len(sig) > 0 {
		if !assistant {
			d.fail(where+".thoughtSignature", "a thought signature on a user part cannot be replayed")
			return
		}
		m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: sig, Producer: decodedProducer}})
	}
	var f fantasy.File
	member := "fileData"
	if blob, ok := data["inlineData"]; ok {
		member = "inlineData"
		haveData := false
		d.with(where+".inlineData", blob, func(name string) {
			switch name {
			case "mimeType":
				f.MediaType = d.str()
			case "data":
				haveData = true
				var err error
				if f.Data, err = readBytes(d.dec, &d.s); err != nil {
					d.fail(d.at, "inline data must be base64")
				}
			default:
				if r := d.raw(); r.Kind() != 'n' {
					d.fail(d.at, "inlineData member "+name+" cannot be represented")
				}
			}
		})
		if d.err == nil && !haveData {
			d.fail(where+".inlineData.data", "inline data requires data")
		}
	} else {
		d.with(where+".fileData", data["fileData"], func(name string) {
			switch name {
			case "mimeType":
				f.MediaType = d.str()
			case "fileUri":
				f.URL = d.str()
			default:
				if r := d.raw(); r.Kind() != 'n' {
					d.fail(d.at, "fileData member "+name+" cannot be represented")
				}
			}
		})
		if d.err == nil && f.URL == "" {
			d.fail(where+".fileData.fileUri", "file data requires fileUri")
		}
	}
	if d.err == nil && f.MediaType == "" {
		// fantasy.File has no media type to replay this without.
		d.fail(where+"."+member+".mimeType", "a file part requires a mimeType, which fantasy replays it by")
	}
	if d.err != nil {
		return
	}
	m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartFile, File: &f})
}

// providerPart keeps a part this package does not model as it came, to be
// replayed verbatim. Only a model turn replays one, and only a part whose
// data repeats no member name. typ is the member that holds the part's
// data, the least of its names as the client names it, or
// functionResponse for a response in a model turn.
func (d *requestDecoder) providerPart(where string, v jsontext.Value, other map[string]jsontext.Value, isResponse, assistant bool, m *fantasy.Message) {
	if !assistant {
		d.fail(where, "a user turn cannot replay this part")
		return
	}
	if jsonr.HasDuplicateNames(v) {
		d.err = repeatedNames(where)
		return
	}
	typ := "part"
	for k := range other {
		if typ == "part" || k < typ {
			typ = k // the data member, normally the only one
		}
	}
	if isResponse {
		typ = "functionResponse"
	}
	m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.Provider{Producer: decodedProducer, Type: typ, Data: v}})
}

// systemInstruction maps a system instruction: its text parts become
// Request.System. Its role is the API's placeholder and is not kept.
func (d *requestDecoder) systemInstruction(v jsontext.Value) {
	if v.Kind() == 'n' {
		return
	}
	var parts jsontext.Value
	haveParts := false
	d.with("systemInstruction", v, func(name string) {
		switch name {
		case "role":
			if role := d.str(); role != "" && role != RoleUser {
				d.fail("systemInstruction.role", "system instruction role must be user or empty")
			}
		case "parts":
			parts, haveParts = d.raw(), true
		default:
			d.raw()
			d.fail(d.at, "systemInstruction member "+name+" cannot be represented")
		}
	})
	if d.err != nil || !haveParts || parts.Kind() == 'n' {
		return
	}
	d.list("systemInstruction.parts", parts, func(where string, p jsontext.Value) {
		if p.Kind() != '{' {
			d.fail(where, "a system instruction part must be an object")
			return
		}
		var text string
		haveText := false
		d.with(where, p, func(name string) {
			switch name {
			case "text":
				text, haveText = d.str(), true
			default:
				if r := d.raw(); r.Kind() != 'n' {
					d.fail(d.at, "system instruction parts must be text")
				}
			}
		})
		if d.err == nil && haveText && text != "" {
			d.req.System = append(d.req.System, fantasy.TextPart(text))
		}
	})
}
