package generatecontent

import (
	"encoding/json/jsontext"
	"strconv"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/reqdec"
)

// readContents maps contents: one message per Content.
func (d *requestDecoder) readContents(v jsontext.Value) {
	d.req.Messages = d.req.Messages[:0] // a repeated member: the last wins
	if v.Kind() != '[' {
		d.Fail("contents", "contents must be an array")
		return
	}
	n := 0
	d.List("contents", v, func(where string, e jsontext.Value) {
		var role string
		var parts jsontext.Value
		haveParts := false
		d.With(where, e, func(name string) {
			switch name {
			case "role":
				role = d.Str()
			case "parts":
				parts, haveParts = d.Raw(), true
			default:
				d.Raw()
				d.Fail(d.At, "content member "+name+" cannot be represented")
			}
		}, true)
		if d.Err != nil {
			return
		}
		m := fantasy.Message{Role: fantasy.RoleUser}
		switch role {
		case RoleUser:
		case RoleModel:
			m.Role = fantasy.RoleAssistant
		default:
			d.Fail(where+".role", "role must be user or model")
			return
		}
		if !haveParts || parts.Kind() != '[' || len(parts) <= 2 {
			d.Fail(where+".parts", "parts must be an array with at least one part")
			return
		}
		d.List(where+".parts", parts, func(pw string, p jsontext.Value) { d.part(pw, p, &m) })
		if d.Err != nil {
			return
		}
		// A content that maps to no part would vanish on replay.
		if len(m.Parts) == 0 {
			d.Fail(where, "the content holds no part that can be replayed")
			return
		}
		d.req.Messages = append(d.req.Messages, m)
		n++
	})
	if d.Err == nil && n == 0 {
		d.Fail("contents", "contents must not be empty")
	}
	if d.Err == nil {
		pairCalls(d.req.Messages)
	}
}

// pairCalls gives every function call without an id one, call_1, call_2, ...
// in order, passing over those the client used, and every function response
// without one the id of the call it answers: the first call of its name not
// answered yet, which is how the API pairs them. Gemini needs no ids, but
// every other API pairs a result with its call by nothing else.
func pairCalls(msgs []fantasy.Message) {
	used := map[string]bool{}
	answered := map[string]bool{} // by id, from the start for a response that names one
	missing := false
	each := func(f func(call *fantasy.ToolCall, res *fantasy.ToolResult)) {
		for i := range msgs {
			for j := range msgs[i].Parts {
				if p := &msgs[i].Parts[j]; p.ToolCall != nil || p.ToolResult != nil {
					f(p.ToolCall, p.ToolResult)
				}
			}
		}
	}
	each(func(call *fantasy.ToolCall, res *fantasy.ToolResult) {
		id := ""
		if call != nil {
			id = call.ID
		} else {
			id = res.CallID
			answered[id] = id != ""
		}
		used[id] = true
		missing = missing || id == ""
	})
	if !missing {
		return
	}
	n := 0
	next := func() string {
		for {
			n++
			if id := "call_" + strconv.Itoa(n); !used[id] {
				return id
			}
		}
	}
	open := map[string][]string{} // the ids of the calls so far, by name
	each(func(call *fantasy.ToolCall, res *fantasy.ToolResult) {
		if call != nil {
			if call.ID == "" {
				call.ID = next()
			}
			open[call.Name] = append(open[call.Name], call.ID)
			return
		}
		for ids := open[res.Name]; res.CallID == "" && len(ids) > 0; ids = open[res.Name] {
			if !answered[ids[0]] {
				res.CallID = ids[0]
			}
			open[res.Name] = ids[1:]
		}
		if res.CallID == "" {
			res.CallID = next() // it answers no call, which is for the upstream to refuse
		}
		answered[res.CallID] = true
	})
}

// part maps one part of a message, appending what it becomes to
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
	d.With(where, v, func(name string) {
		n++
		switch name {
		case "text":
			text = d.Str()
		case "thought":
			if b := d.Boolean(d.At); b != nil {
				thought = *b
			}
		case "thoughtSignature":
			var err error
			if sig, err = readBytes(d.D, &d.S); err != nil {
				d.Fail(d.At, "thoughtSignature must be base64")
			}
		case "inlineData", "fileData", "functionCall", "functionResponse":
			if r := d.Raw(); r.Kind() != 'n' {
				data[name] = r
			}
		default:
			r := d.Raw()
			if other == nil {
				other = map[string]jsontext.Value{}
			}
			other[name] = r
		}
	}, true)
	if d.Err != nil {
		return
	}
	if n == 0 {
		d.Fail(where, "a part has no member")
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
		d.Fail(where, "a part holds more than one data member")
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
			d.Fail(where+".text", "a part holds text or a data member, not both")
			return
		}
		for name, v := range other {
			if v.Kind() != 'n' {
				d.Fail(where+"."+name, "member "+name+" beside a data member cannot be represented")
				return
			}
		}
	}
	if thought {
		d.Fail(where+".thought", "thought is only meaningful on a text part")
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
			d.Fail(where+"."+name, "member "+name+" on a text part cannot be represented")
		}
	}
	if d.Err != nil {
		return
	}
	if thought {
		if !assistant {
			d.Fail(where+".thought", "a thought belongs in a model turn")
			return
		}
		// An empty thought carries nothing.
		if text != "" || len(sig) > 0 {
			m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: text, Signature: sig, Producer: d.producer}})
		}
		return
	}
	if len(sig) > 0 {
		if !assistant {
			d.Fail(where+".thoughtSignature", "a thought signature on a user part cannot be replayed")
			return
		}
		m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: sig, Producer: d.producer}})
	}
	if text != "" {
		m.Parts = append(m.Parts, fantasy.TextPart(text))
	}
}

// functionCall maps a function call; a signature on the part rides before
// it. The arguments are kept raw, so they must not repeat a member name.
func (d *requestDecoder) functionCall(where string, v jsontext.Value, sig []byte, assistant bool, m *fantasy.Message) {
	if !assistant {
		d.Fail(where+".functionCall", "a function call belongs in a model turn")
		return
	}
	if len(sig) > 0 {
		m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: sig, Producer: d.producer}})
	}
	var call fantasy.ToolCall
	call.Input = jsontext.Value("{}")
	d.With(where+".functionCall", v, func(name string) {
		switch name {
		case "name":
			call.Name = d.Str()
		case "id":
			call.ID = d.Str()
			call.ItemID = call.ID
		case "args":
			if r := d.Raw(); r.Kind() != 'n' {
				if !d.RawOK(d.At, r) {
					return
				}
				call.Input = r
			}
		default:
			if r := d.Raw(); r.Kind() != 'n' {
				d.Fail(d.At, "functionCall member "+name+" cannot be represented")
			}
		}
	}, true)
	if d.Err != nil {
		return
	}
	if call.Name == "" {
		d.Fail(where+".functionCall.name", "a function call requires a name")
		return
	}
	if call.Input.Kind() != '{' {
		d.Fail(where+".functionCall.args", "function call arguments must be an object")
		return
	}
	m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &call})
}

// functionResponse maps a function response to a tool result. A result is
// {"output": text} or {"error": text}; anything else has no carrier in
// fantasy and is refused.
func (d *requestDecoder) functionResponse(where string, v jsontext.Value, sig []byte, m *fantasy.Message) {
	if len(sig) > 0 {
		d.Fail(where+".thoughtSignature", "a thought signature on a function response cannot be replayed")
		return
	}
	var res fantasy.ToolResult
	var response jsontext.Value
	haveResponse := false
	d.With(where+".functionResponse", v, func(name string) {
		switch name {
		case "name":
			res.Name = d.Str()
		case "id":
			res.CallID = d.Str()
		case "response":
			if r := d.Raw(); r.Kind() != 'n' {
				response, haveResponse = r, true
			}
		default:
			if r := d.Raw(); r.Kind() != 'n' {
				d.Fail(d.At, "functionResponse member "+name+" cannot be represented")
			}
		}
	}, true)
	if d.Err != nil {
		return
	}
	if res.Name == "" {
		d.Fail(where+".functionResponse.name", "a function response requires a name")
		return
	}
	if haveResponse {
		if response.Kind() != '{' {
			d.Fail(where+".functionResponse.response", "function response must be an object")
			return
		}
		var text string
		isErr, have := false, false
		d.With(where+".functionResponse.response", response, func(name string) {
			r := d.Raw()
			switch name {
			case "output", "error":
				if have {
					d.Fail(d.At, "a function response holds output or error, not both")
					return
				}
				have, isErr = true, name == "error"
				if r.Kind() == '"' {
					text = reqdec.Unquote(r)
				} else {
					d.Fail(d.At, "function response "+name+" must be a string: a structured result has no carrier")
				}
			default:
				if r.Kind() != 'n' {
					d.Fail(d.At, "function response member "+name+" cannot be represented")
				}
			}
		}, true)
		if d.Err != nil {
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
			d.Fail(where+".thoughtSignature", "a thought signature on a user part cannot be replayed")
			return
		}
		m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: sig, Producer: d.producer}})
	}
	var f fantasy.File
	member := "fileData"
	if blob, ok := data["inlineData"]; ok {
		member = "inlineData"
		haveData := false
		d.With(where+".inlineData", blob, func(name string) {
			switch name {
			case "mimeType":
				f.MediaType = d.Str()
			case "data":
				haveData = true
				var err error
				if f.Data, err = readBytes(d.D, &d.S); err != nil {
					d.Fail(d.At, "inline data must be base64")
				}
			default:
				if r := d.Raw(); r.Kind() != 'n' {
					d.Fail(d.At, "inlineData member "+name+" cannot be represented")
				}
			}
		}, true)
		if d.Err == nil && !haveData {
			d.Fail(where+".inlineData.data", "inline data requires data")
		}
	} else {
		d.With(where+".fileData", data["fileData"], func(name string) {
			switch name {
			case "mimeType":
				f.MediaType = d.Str()
			case "fileUri":
				f.URL = d.Str()
			default:
				if r := d.Raw(); r.Kind() != 'n' {
					d.Fail(d.At, "fileData member "+name+" cannot be represented")
				}
			}
		}, true)
		if d.Err == nil && f.URL == "" {
			d.Fail(where+".fileData.fileUri", "file data requires fileUri")
		}
	}
	if d.Err == nil && f.MediaType == "" {
		// fantasy.File has no media type to replay this without.
		d.Fail(where+"."+member+".mimeType", "a file part requires a mimeType, which fantasy replays it by")
	}
	if d.Err != nil {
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
		d.Fail(where, "a user turn cannot replay this part")
		return
	}
	if !d.RawOK(where, v) {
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
	m.Parts = append(m.Parts, fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: d.producer, Type: typ, Data: v}})
}

// systemInstruction maps a system instruction: its text parts become
// Request.System. Its role is the API's placeholder and is not kept.
func (d *requestDecoder) systemInstruction(v jsontext.Value) {
	if v.Kind() == 'n' {
		return
	}
	var parts jsontext.Value
	haveParts := false
	d.With("systemInstruction", v, func(name string) {
		switch name {
		case "role":
			if role := d.Str(); role != "" && role != RoleUser {
				d.Fail("systemInstruction.role", "system instruction role must be user or empty")
			}
		case "parts":
			parts, haveParts = d.Raw(), true
		default:
			d.Raw()
			d.Fail(d.At, "systemInstruction member "+name+" cannot be represented")
		}
	}, true)
	if d.Err != nil || !haveParts || parts.Kind() == 'n' {
		return
	}
	d.List("systemInstruction.parts", parts, func(where string, p jsontext.Value) {
		if p.Kind() != '{' {
			d.Fail(where, "a system instruction part must be an object")
			return
		}
		var text string
		haveText := false
		d.With(where, p, func(name string) {
			switch name {
			case "text":
				text, haveText = d.Str(), true
			default:
				if r := d.Raw(); r.Kind() != 'n' {
					d.Fail(d.At, "system instruction parts must be text")
				}
			}
		}, true)
		if d.Err == nil && haveText && text != "" {
			d.req.System = append(d.req.System, fantasy.TextPart(text))
		}
	})
}
