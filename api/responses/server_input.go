package responses

// The input-item half of DecodeRequest: mapping the input array's message,
// reasoning, function_call and function_call_output items to fantasy
// messages and parts. Split from server_request.go to keep both files under
// the 800-line limit; the requestDecoder type and its scalar readers live
// there.

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
)

// input reads the input member: a string (one user message) or an array
// of items.
func (d *requestDecoder) input() {
	switch d.D.PeekKind() {
	case '"':
		if s := d.Str(); d.Err == nil && s != "" {
			d.items++
			d.req.Messages = append(d.req.Messages, fantasy.Message{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.TextPart(s)}})
		}
	case '[':
		_, err := d.D.ReadToken()
		d.ReadErr(err)
		for i := 0; d.Err == nil && d.D.PeekKind() != ']'; i++ {
			d.item(i)
		}
		if d.Err == nil {
			_, err := d.D.ReadToken()
			d.ReadErr(err)
		}
	default:
		d.Fail("input", "input must be a string or an array")
	}
}

// item maps one input item.
func (d *requestDecoder) item(i int) {
	where := "input[" + strconv.Itoa(i) + "]"
	var it Item
	d.At = where
	if err := it.UnmarshalJSONFrom(d.D); err != nil {
		d.Fail(where, "invalid item: "+strings.TrimPrefix(err.Error(), API+": "))
		return
	}
	if len(it.Raw) > 0 {
		d.Fail(where+".type", "input item type "+it.Type+" cannot be represented")
		return
	}
	if it.Name != "" && it.Type != ItemFunctionCall {
		d.Fail(where+".name", "input item member name cannot be represented")
		return
	}
	for k := range it.Extra {
		d.Fail(where+"."+k, "input item member "+k+" cannot be represented")
		return
	}
	d.items++
	switch {
	case it.Type == ItemMessage || it.Type == "" && it.Role != "":
		d.message(where, &it)
	case it.Type == ItemFunctionCall:
		d.call(where, &it)
	case it.Type == ItemFunctionCallOutput:
		d.callOutput(where, &it)
	case it.Type == ItemReasoning:
		d.reasoningItem(where, &it)
	default:
		d.Fail(where+".type", "input item requires a type or a role; "+it.Type+" is not an input item type")
	}
}

// call maps a function_call item to a tool call part. One cut off by
// max_output_tokens (status incomplete) keeps its partial arguments as an
// Invalid call.
func (d *requestDecoder) call(where string, it *Item) {
	if it.CallID == "" {
		d.Fail(where+".call_id", "function_call item requires call_id")
		return
	}
	if it.Name == "" {
		d.Fail(where+".name", "function_call item requires name")
		return
	}
	cut := it.Status == "incomplete"
	in, bad := toolInput(it.Arguments)
	d.assistant(fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: it.CallID, ItemID: it.ID, Name: it.Name, Input: in, Invalid: bad || cut}})
}

// toolInput reads a call's arguments: the JSON when they are, else the
// text as a JSON string.
func toolInput(args string) (jsontext.Value, bool) {
	if strings.TrimSpace(args) == "" {
		return jsontext.Value("{}"), false
	}
	if v := jsontext.Value(args); v.IsValid() {
		return v, false
	}
	q, _ := jsontext.AppendQuote(nil, args)
	return q, true
}

// callOutput maps a function_call_output item to a tool result: text, or
// text with files, which the client converter sends in a user message after
// the function_call_output.
func (d *requestDecoder) callOutput(where string, it *Item) {
	if it.CallID == "" {
		d.Fail(where+".call_id", "function_call_output item requires call_id")
		return
	}
	res := &fantasy.ToolResult{CallID: it.CallID}
	if it.Output.Parts == nil {
		res.Parts = []fantasy.Part{fantasy.TextPart(it.Output.Text)}
	} else {
		res.Parts = d.contentParts(where+".output", it.Output.Parts, true)
	}
	if d.Err != nil {
		return
	}
	// An output of "" (or none, which the API refuses) is an empty result.
	d.add(fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(*res)}})
}

// reasoningItem maps a reasoning item to reasoning that replays by its
// encrypted content, or, when the response is stored, by its id.
func (d *requestDecoder) reasoningItem(where string, it *Item) {
	r := &fantasy.Reasoning{Producer: fantasy.ProducerOf(API, d.req.Model), ID: it.ID, Encrypted: []byte(it.EncryptedContent)}
	// The converter replays reasoning only to its own producer. A model
	// name carrying the producer's "#tag" separator (fantasy.ProducerOf /
	// From) cannot round-trip, so such reasoning would be silently dropped
	// on re-encode; reject it rather than lose it.
	if !r.From(API, d.req.Model) {
		d.Fail(where, "reasoning cannot replay to model "+d.req.Model+": the model name collides with the reasoning producer tag")
		return
	}
	// Summary parts are joined with a builder: the naive concatenation
	// copied the text so far once per part, which a long reasoning item
	// made quadratic.
	var summary strings.Builder
	for i, p := range it.Summary {
		at := where + ".summary[" + strconv.Itoa(i) + "]"
		if p.Type != PartSummaryText {
			d.Fail(at+".type", "a summary part must be summary_text, got "+p.Type)
			return
		}
		d.noExtra(at, p.Extra)
		if d.Err != nil {
			return
		}
		if p.Text != "" {
			if summary.Len() > 0 {
				summary.WriteString("\n\n")
			}
			summary.WriteString(p.Text)
		}
	}
	r.Text = summary.String()
	// gpt-oss replays raw reasoning as reasoning_text content. It decodes to
	// the same Reasoning.Text and re-encodes as summary_text: a loss only for
	// a server that replays the raw content field (see serverRequestLosses).
	for i, p := range it.Content.Parts {
		at := where + ".content[" + strconv.Itoa(i) + "]"
		if p.Type != PartReasoningText || p.Refusal != "" {
			d.Fail(at+".type", "reasoning content must be reasoning_text, got "+p.Type)
			return
		}
		d.noExtra(at, p.Extra)
		if d.Err != nil {
			return
		}
	}
	contentText := it.Content.String()
	if r.Text != "" && contentText != "" {
		d.Fail(where+".content", "a reasoning item cannot carry both summary and content text")
		return
	}
	if r.Text == "" {
		r.Text = contentText
	}
	if len(r.Encrypted) == 0 && !(d.opts.Store != nil && *d.opts.Store && r.ID != "") {
		d.Fail(where+".encrypted_content", "a reasoning item without encrypted_content cannot be replayed: store the response or request reasoning.encrypted_content")
		return
	}
	d.assistant(fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: r})
}

// systemMessage appends a system or developer message item to System.
func (d *requestDecoder) systemMessage(where string, it *Item) {
	parts := d.contentParts(where+".content", content(it), true)
	for _, p := range parts {
		if p.Kind != fantasy.PartText {
			d.Fail(where+".content", it.Role+" message content can only hold text")
			return
		}
	}
	if len(parts) == 0 {
		d.Fail(where+".content", "message requires content")
		return
	}
	d.req.System = append(d.req.System, parts...)
}

// content is it's content as a one-part list when it is a string.
func content(it *Item) []ContentPart {
	if it.Content.Parts == nil {
		if it.Content.Text == "" {
			return nil
		}
		return []ContentPart{{Type: PartInputText, Text: it.Content.Text}}
	}
	return it.Content.Parts
}

// message maps a user or assistant message item.
func (d *requestDecoder) message(where string, it *Item) {
	var role fantasy.Role
	switch it.Role {
	case "user":
		role = fantasy.RoleUser
	case "assistant":
		role = fantasy.RoleAssistant
	case "system", "developer":
		d.systemMessage(where, it)
		return
	default:
		d.Fail(where+".role", "unknown message role "+it.Role)
		return
	}
	parts := d.contentParts(where+".content", content(it), role == fantasy.RoleUser)
	if d.Err != nil {
		return
	}
	if len(parts) == 0 {
		d.Fail(where+".content", "message requires content")
		return
	}
	d.add(fantasy.Message{Role: role, Parts: parts})
}

// contentParts maps the content parts ps; files are read only where files
// may appear (user messages and tool output). Empty text parts carry
// nothing and are left out.
func (d *requestDecoder) contentParts(where string, ps []ContentPart, files bool) []fantasy.Part {
	var parts []fantasy.Part
	for i := range ps {
		p := &ps[i]
		at := where + "[" + strconv.Itoa(i) + "]"
		switch p.Type {
		case PartInputText, PartOutputText:
			if p.Text != "" {
				parts = append(parts, fantasy.TextPart(p.Text))
			}
			d.noExtra(at, p.Extra)
		case PartInputImage, PartInputFile:
			if !files {
				d.Fail(at+".type", "a "+p.Type+" part is not valid here")
				return nil
			}
			d.noExtra(at, p.Extra)
			if f := d.file(at, p); f != nil {
				parts = append(parts, fantasy.Part{Kind: fantasy.PartFile, File: f})
			}
			if d.Err != nil {
				return nil
			}
		case PartRefusal:
			d.Fail(at+".type", "a refusal part cannot be represented")
			return nil
		default:
			d.Fail(at+".type", "content part type "+p.Type+" cannot be represented")
			return nil
		}
	}
	return parts
}

// noExtra rejects the members of a content part fantasy cannot carry.
func (d *requestDecoder) noExtra(where string, extra map[string]jsontext.Value) {
	for k := range extra {
		d.Fail(where+"."+k, "content part member "+k+" cannot be represented")
		return
	}
}

// file maps an image or file part to a fantasy.File. One held by file_id
// has no shape the client sends back and is rejected. A fetched file has
// no media type on the wire: an image is image/* and a file
// application/pdf, which each map back to their part. Image detail and a
// file's filename travel in File.Detail and File.Name; inline file_data
// without a filename is refused, since the client would invent one
// (document.pdf) on the way back out.
func (d *requestDecoder) file(where string, p *ContentPart) *fantasy.File {
	d.At = where
	switch {
	case p.Type == PartInputImage && p.FileID == "" && p.ImageURL != "":
		if strings.HasPrefix(p.ImageURL, "data:") {
			mt, data, err := decodeDataURL(p.ImageURL)
			if err != nil || !strings.HasPrefix(mt, "image/") {
				d.Fail(where+".image_url", "image_url must be an http(s) URL or a base64 data URL of an image")
				return nil
			}
			return &fantasy.File{MediaType: mt, Data: data, Detail: p.Detail}
		}
		return &fantasy.File{MediaType: "image/*", URL: p.ImageURL, Detail: p.Detail}
	case p.Type == PartInputFile && p.FileID == "" && p.FileURL != "":
		return &fantasy.File{MediaType: "application/pdf", URL: p.FileURL, Name: p.Filename}
	case p.Type == PartInputFile && p.FileID == "" && p.FileData != "":
		mt, data, err := decodeDataURL(p.FileData)
		if err != nil || mt != "application/pdf" {
			// Any other type is refused here: the client sends a text file
			// as input_text, and no other at all.
			d.Fail(where+".file_data", "file_data must be a base64 data URL of a PDF")
			return nil
		}
		if p.Filename == "" {
			d.Fail(where+".filename", "input_file with file_data requires filename")
			return nil
		}
		return &fantasy.File{MediaType: mt, Data: data, Name: p.Filename}
	}
	if p.Type == PartInputImage {
		d.Fail(where+".image_url", "an input_image part requires image_url (file_id cannot be represented)")
	} else {
		d.Fail(where, "an input_file part requires file_url or file_data (file_id cannot be represented)")
	}
	return nil
}

// decodeDataURL reads data:<media type>;base64,<data>.
func decodeDataURL(raw string) (mt string, data []byte, err error) {
	meta, b64, ok := strings.Cut(strings.TrimPrefix(raw, "data:"), ",")
	if !ok || !strings.HasSuffix(meta, ";base64") {
		return "", nil, errNotBase64
	}
	data, err = base64.StdEncoding.DecodeString(b64)
	return strings.TrimSuffix(meta, ";base64"), data, err
}

var errNotBase64 = errors.New("responses: not a base64 data URL")

// add appends m, folding consecutive assistant items and tool results
// into one message each, as history is replayed in item order either way.
func (d *requestDecoder) add(m fantasy.Message) {
	if n := len(d.req.Messages); n > 0 && (m.Role == fantasy.RoleAssistant || m.Role == fantasy.RoleTool) && d.req.Messages[n-1].Role == m.Role {
		d.req.Messages[n-1].Parts = append(d.req.Messages[n-1].Parts, m.Parts...)
		return
	}
	d.req.Messages = append(d.req.Messages, m)
}

func (d *requestDecoder) assistant(p fantasy.Part) {
	d.add(fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{p}})
}
