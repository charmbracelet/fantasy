package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"

	"charm.land/fantasy/v2/internal/jsonr"
)

// names are the strings Name returns without allocating, per-delta event
// types first since they are checked in order.
var names = [...]string{
	EventTextDelta, EventSummaryTextDelta, EventArgumentsDelta, EventReasoningTextDelta, EventRefusalDelta,
	EventItemAdded, EventItemDone, EventContentPartAdded, EventContentPartDone, EventTextDone, EventAnnotationAdded,
	EventSummaryPartAdded, EventSummaryPartDone, EventSummaryTextDone, EventReasoningTextDone,
	EventArgumentsDone, EventRefusalDone, EventCreated, EventInProgress, EventQueued,
	EventCompleted, EventIncomplete, EventFailed, EventError,
	ItemMessage, ItemFunctionCall, ItemFunctionCallOutput, ItemReasoning, ItemReference, ItemWebSearchCall,
	PartOutputText, PartRefusal, PartSummaryText, PartReasoningText, PartInputText,
	"assistant", "completed", "incomplete", "in_progress", "failed", "response",
}

var (
	errTrailing = errors.New("responses: trailing data after the JSON value")
	errContent  = errors.New("responses: content must be a string or an array")
)

// UnmarshalJSONFrom decodes one stream payload in a single pass, keeping
// only the members the client uses.
func (e *StreamEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	var s []byte
	return e.decode(d, &s, false)
}

// pendingMember is a member read before the event's type: its raw value
// waits until the type says whether the event is one this client reads.
type pendingMember struct {
	name string
	raw  []byte
}

// decode reads one event whatever the member order. An event type this
// client does not handle (response.mcp_call_arguments.delta has an object
// delta, others differ again) must not fail the stream on members it never
// reads, so members that arrive before type are held raw until type is
// known; the API sends type first, which keeps that path rare. An event
// whose (first) unhandled type is found decodes to its Type alone.
// capture is Options.CaptureExtra: it copies unmodeled response members
// into infoExtra for ResponseInfo.Extra; off skips them unread.
func (e *StreamEvent) decode(d *jsontext.Decoder, s *[]byte, capture bool) error {
	*e = StreamEvent{}
	var pending []pendingMember
	typed, unknown := false, false
	err := jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch {
		case unknown:
			return d.SkipValue() // the first unhandled type stands, as in fast.event
		case string(name) == "type":
			e.Type, err = jsonr.Name(d, s, API, names[:])
			if err != nil {
				return err
			}
			typed = true
			unknown = e.Type != "" && !knownEvent(e.Type)
			if !unknown {
				err = e.flush(pending, s, capture)
				pending = nil
			}
			return err
		case !typed:
			raw, err := d.ReadValue()
			if err != nil {
				return err
			}
			pending = append(pending, pendingMember{string(name), append([]byte(nil), raw...)})
			return nil
		}
		return e.member(d, s, string(name), capture)
	})
	if err != nil {
		return err
	}
	if unknown {
		*e = StreamEvent{Type: e.Type}
		return nil
	}
	return e.flush(pending, s, capture) // no type at all: decode what came
}

// flush decodes the members held before type.
func (e *StreamEvent) flush(pending []pendingMember, s *[]byte, capture bool) error {
	for _, m := range pending {
		sd := jsontext.NewDecoder(bytes.NewReader(m.raw), jsontext.AllowDuplicateNames(true))
		if err := e.member(sd, s, m.name, capture); err != nil {
			return err
		}
	}
	return nil
}

// member decodes the member name of an event whose type is known or absent.
func (e *StreamEvent) member(d *jsontext.Decoder, s *[]byte, name string, capture bool) (err error) {
	switch name {
	case "delta":
		e.Delta, err = jsonr.String(d, s, API)
	case "output_index":
		e.OutputIndex, err = readInt(d)
	case "content_index":
		e.ContentIndex, err = readInt(d)
	case "summary_index":
		e.SummaryIndex, err = readInt(d)
	case "item":
		err = e.Item.decodeValue(d, false)
	case "annotation":
		e.Annotation, err = jsonr.Raw(d)
	case "annotation_index":
		e.AnnotationIndex, err = readInt(d)
	case "response":
		err = e.Response.decode(d, s, false, capture)
	case "error":
		err = e.Error.decode(d, s)
	// error events send the body flat.
	case "code":
		e.Error.Code, err = readCode(d, s)
	case "message":
		e.Error.Message, err = jsonr.String(d, s, API)
	case "param":
		e.Error.Param, err = jsonr.String(d, s, API)
	default:
		err = d.SkipValue()
	}
	return err
}

// handled lists the event types stream.handle reads members of, hot ones
// first; a table, not a switch, which compiled to 3 KiB more code.
var handled = [...]string{
	EventTextDelta, EventArgumentsDelta, EventSummaryTextDelta, EventReasoningTextDelta, EventRefusalDelta,
	EventItemAdded, EventItemDone, EventAnnotationAdded, EventSummaryPartAdded,
	EventCreated, EventInProgress, EventQueued, EventCompleted, EventIncomplete, EventFailed, EventError,
}

// knownEvent reports whether stream.handle reads the members of event type
// t; the rest (content parts, *.done text events, tool progress, future
// types) are skipped whole, so what they carry cannot fail the stream.
func knownEvent(t string) bool {
	for _, h := range handled {
		if h == t {
			return true
		}
	}
	return false
}

// readInt reads an index; the stream bounds-checks it before use.
func readInt(d *jsontext.Decoder) (int, error) {
	n, err := jsonr.Int(d, API)
	return int(n), err
}

// readCode reads an error code, which some servers send as a number.
func readCode(d *jsontext.Decoder, s *[]byte) (string, error) {
	if d.PeekKind() == '0' {
		v, err := d.ReadValue()
		return string(v), err
	}
	return jsonr.String(d, s, API)
}

// Not inlined: each inlined copy would duplicate the member closure.
//
//go:noinline
func (r *Response) decode(d *jsontext.Decoder, s *[]byte, full, capture bool) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "id":
			r.ID, err = jsonr.String(d, s, API)
		case "model":
			r.Model, err = jsonr.String(d, s, API)
		case "status":
			r.Status, err = jsonr.Name(d, s, API, names[:])
		case "usage":
			err = r.Usage.decode(d, s)
		case "error":
			err = r.Error.decode(d, s)
		case "incomplete_details":
			if !capture {
				err = jsonr.Object(d, s, API, func(name []byte) (err error) {
					if string(name) == "reason" {
						r.IncompleteDetails.Reason, err = jsonr.String(d, s, API)
						return err
					}
					return d.SkipValue()
				})
				break
			}
			var v jsontext.Value
			v, err = d.ReadValue()
			if err != nil {
				return err
			}
			jsonr.InfoExtraKey(&r.infoExtra, "incomplete_details", v)
			if v.Kind() == 'n' {
				return nil
			}
			sub := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
			return jsonr.Object(sub, s, API, func(name []byte) (err error) {
				if string(name) == "reason" {
					r.IncompleteDetails.Reason, err = jsonr.String(sub, s, API)
					return err
				}
				return sub.SkipValue()
			})
		case "service_tier":
			if !capture {
				r.ServiceTier, err = jsonr.String(d, s, API)
				break
			}
			var v jsontext.Value
			v, err = d.ReadValue()
			if err != nil {
				return err
			}
			var b []byte
			b, err = jsonr.StrValue(v, s, API)
			if err != nil {
				return err
			}
			r.ServiceTier = string(b)
			jsonr.InfoExtraKey(&r.infoExtra, "service_tier", v)
		default:
			if !capture {
				if !full {
					return d.SkipValue()
				}
				switch string(name) {
				case "object":
					r.Object, err = jsonr.String(d, s, API)
				case "output":
					r.Output, err = decodeItems(d)
				default:
					err = jsonr.Extra(d, &r.Extra, name)
				}
				break
			}
			key := string(name) // name is invalid after the next read
			if !full {
				switch key {
				case "object", "output":
					return d.SkipValue()
				}
				var v jsontext.Value
				if v, err = d.ReadValue(); err != nil {
					return err
				}
				jsonr.InfoExtraKey(&r.infoExtra, key, v)
				return nil
			}
			switch key {
			case "object":
				r.Object, err = jsonr.String(d, s, API)
			case "output":
				r.Output, err = decodeItems(d)
			default:
				var v jsontext.Value
				if v, err = d.ReadValue(); err != nil {
					return err
				}
				jsonr.ExtraValueKey(&r.Extra, key, v)
				jsonr.InfoExtraKey(&r.infoExtra, key, v)
			}
		}
		return err
	})
}

func decodeItems(d *jsontext.Decoder) ([]Item, error) {
	if d.PeekKind() == 'n' {
		return nil, d.SkipValue()
	}
	if t, err := d.ReadToken(); err != nil {
		return nil, err
	} else if t.Kind() != '[' {
		return nil, fmt.Errorf("responses: output must be an array, got %s", t.Kind())
	}
	items := []Item{}
	for d.PeekKind() != ']' {
		var it Item
		if err := it.decodeValue(d, true); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	_, err := d.ReadToken()
	return items, err
}

func (u *Usage) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "input_tokens":
			u.InputTokens, err = jsonr.Int(d, API)
		case "output_tokens":
			u.OutputTokens, err = jsonr.Int(d, API)
		case "total_tokens":
			u.TotalTokens, err = jsonr.Int(d, API)
		case "input_tokens_details":
			err = jsonr.Object(d, s, API, func(name []byte) (err error) {
				switch string(name) {
				case "cached_tokens":
					u.InputTokensDetails.CachedTokens, err = jsonr.Int(d, API)
				case "cache_write_tokens":
					u.InputTokensDetails.CacheWriteTokens, err = jsonr.Int(d, API)
				default:
					err = d.SkipValue()
				}
				return err
			})
		case "output_tokens_details":
			err = jsonr.Object(d, s, API, func(name []byte) (err error) {
				if string(name) == "reasoning_tokens" {
					u.OutputTokensDetails.ReasoningTokens, err = jsonr.Int(d, API)
					return err
				}
				return d.SkipValue()
			})
		default:
			err = d.SkipValue()
		}
		return err
	})
}

func (e *ErrorBody) decode(d *jsontext.Decoder, s *[]byte) error {
	if d.PeekKind() == '"' { // some servers send the error as a bare string
		var err error
		e.Message, err = jsonr.String(d, s, API)
		return err
	}
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			e.Type, err = jsonr.String(d, s, API)
		case "code":
			e.Code, err = readCode(d, s)
		case "message":
			e.Message, err = jsonr.String(d, s, API)
		case "param":
			e.Param, err = jsonr.String(d, s, API)
		case "resets_in_seconds":
			e.ResetsInSeconds, err = jsonr.Int(d, API)
		default:
			err = d.SkipValue()
		}
		return err
	})
}

// opaque reports whether items of type typ are kept verbatim in Raw: the
// types this package models are the client's own plus easy messages.
func opaque(typ string) bool {
	switch typ {
	case "", ItemMessage, ItemFunctionCall, ItemFunctionCallOutput, ItemReasoning, ItemReference:
		return false
	}
	return true
}

// decodeValue reads one item. Opaque types keep a copy of the JSON in
// Raw and nothing else, since their members may have any shape (an
// object-valued "output"); with full, unknown members of modeled items go
// to Extra. Items arrive once each, so the extra pass that finds the type
// stays off the per-delta path.
func (it *Item) decodeValue(d *jsontext.Decoder, full bool) error {
	v, err := d.ReadValue()
	if err != nil {
		return err
	}
	*it = Item{}
	switch v.Kind() {
	case 'n':
		return nil
	case '{':
	default:
		return fmt.Errorf("responses: item must be an object, got %s", v.Kind())
	}
	var s []byte
	sub := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	typ := ""
	err = jsonr.Object(sub, &s, API, func(name []byte) (err error) {
		if string(name) == "type" {
			typ, err = jsonr.Name(sub, &s, API, names[:])
			return err
		}
		return sub.SkipValue()
	})
	if err != nil {
		return err
	}
	if opaque(typ) {
		*it = Item{Type: typ, Raw: bytes.Clone(v)}
		return nil
	}
	sub.Reset(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	return it.members(sub, &s, full)
}

func (it *Item) members(d *jsontext.Decoder, s *[]byte, full bool) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			it.Type, err = jsonr.Name(d, s, API, names[:])
		case "id":
			it.ID, err = jsonr.String(d, s, API)
		case "role":
			it.Role, err = jsonr.Name(d, s, API, names[:])
		case "status":
			it.Status, err = jsonr.Name(d, s, API, names[:])
		case "content":
			err = it.Content.decode(d, s, full)
		case "call_id":
			it.CallID, err = jsonr.String(d, s, API)
		case "name":
			it.Name, err = jsonr.String(d, s, API)
		case "arguments":
			it.Arguments, err = jsonr.String(d, s, API)
		case "output":
			err = it.Output.decode(d, s, full)
		case "summary":
			it.Summary, err = decodeParts(d, s, full)
		case "encrypted_content":
			it.EncryptedContent, err = jsonr.String(d, s, API)
		default:
			if !full {
				return d.SkipValue()
			}
			err = jsonr.Extra(d, &it.Extra, name)
		}
		return err
	})
}

func (c *Content) decode(d *jsontext.Decoder, s *[]byte, full bool) (err error) {
	*c = Content{}
	switch d.PeekKind() {
	case 'n':
		return d.SkipValue()
	case '"':
		c.Text, err = jsonr.String(d, s, API)
		return err
	case '[':
		c.Parts, err = decodeParts(d, s, full)
		return err
	}
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	return errContent
}

func decodeParts(d *jsontext.Decoder, s *[]byte, full bool) ([]ContentPart, error) {
	if d.PeekKind() == 'n' {
		return nil, d.SkipValue()
	}
	if t, err := d.ReadToken(); err != nil {
		return nil, err
	} else if t.Kind() != '[' {
		return nil, fmt.Errorf("responses: expected array, got %s", t.Kind())
	}
	parts := []ContentPart{}
	for d.PeekKind() != ']' {
		var p ContentPart
		if err := p.decode(d, s, full); err != nil {
			return nil, err
		}
		parts = append(parts, p)
	}
	_, err := d.ReadToken()
	return parts, err
}

func (p *ContentPart) decode(d *jsontext.Decoder, s *[]byte, full bool) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			p.Type, err = jsonr.Name(d, s, API, names[:])
		case "text":
			p.Text, err = jsonr.String(d, s, API)
		case "refusal":
			p.Refusal, err = jsonr.String(d, s, API)
		case "image_url":
			p.ImageURL, err = jsonr.String(d, s, API)
		case "detail":
			p.Detail, err = jsonr.String(d, s, API)
		case "file_id":
			p.FileID, err = jsonr.String(d, s, API)
		case "file_data":
			p.FileData, err = jsonr.String(d, s, API)
		case "file_url":
			p.FileURL, err = jsonr.String(d, s, API)
		case "filename":
			p.Filename, err = jsonr.String(d, s, API)
		case "annotations":
			// Read in every pass, so a done item's and a whole reply's
			// annotations are the same bytes.
			p.Annotations, err = jsonr.Raw(d)
		default:
			if !full {
				return d.SkipValue()
			}
			err = jsonr.Extra(d, &p.Extra, name)
		}
		return err
	})
}

// UnmarshalJSONFrom decodes a whole reply.
func (r *Response) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	*r = Response{}
	var s []byte
	return r.decode(d, &s, true, false)
}

// UnmarshalJSONFrom accepts a string, null, or an array of parts.
func (c *Content) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	var s []byte
	return c.decode(d, &s, true)
}

// parseError reads an error body: {"error":{...}}, {"error":"..."}, a
// bare error object, or the ChatGPT backend's {"detail":"..."}. Foreign
// bodies (proxy HTML) leave it empty.
func parseError(b []byte) ErrorBody {
	var e, top ErrorBody
	var s []byte
	d := jsontext.NewDecoder(bytes.NewReader(b), jsontext.AllowDuplicateNames(true))
	_ = jsonr.Object(d, &s, API, func(name []byte) (err error) {
		switch string(name) {
		case "error":
			err = e.decode(d, &s)
		case "detail":
			if d.PeekKind() == '"' {
				top.Message, err = jsonr.String(d, &s, API)
				return err
			}
			err = d.SkipValue()
		case "type":
			top.Type, err = jsonr.String(d, &s, API)
		case "code":
			top.Code, err = readCode(d, &s)
		case "message":
			top.Message, err = jsonr.String(d, &s, API)
		case "param":
			top.Param, err = jsonr.String(d, &s, API)
		default:
			err = d.SkipValue()
		}
		return err
	})
	if e == (ErrorBody{}) {
		return top
	}
	return e
}

// eventDecoder decodes stream payloads with no per-event setup cost.
type eventDecoder struct {
	fast    fast
	bb      bytes.Buffer
	dec     jsontext.Decoder
	scratch []byte
	capture bool // Options.CaptureExtra
}

// decode tries the scanner (see fast), then jsontext.
func (x *eventDecoder) decode(data []byte, e *StreamEvent) error {
	x.fast.capture = x.capture
	if x.fast.event(data, e) {
		return nil
	}
	return x.slow(data, e)
}

func (x *eventDecoder) slow(data []byte, e *StreamEvent) error {
	// bb aliases data; every string decoded from it is copied before
	// decode returns.
	x.bb = *bytes.NewBuffer(data)
	x.dec.Reset(&x.bb, jsontext.AllowDuplicateNames(true))
	if err := e.decode(&x.dec, &x.scratch, x.capture); err != nil {
		return err
	}
	// PeekKind returns 0 both at EOF and before a byte that cannot start a
	// token (x, }, ~, NUL), so it alone would let trailing garbage through.
	// Read the next token: only io.EOF means the value was the whole body.
	if _, err := x.dec.ReadToken(); err != io.EOF {
		return errTrailing
	}
	return nil
}

// UnmarshalJSONFrom decodes an item with the opaque rule; unknown members
// of modeled items go to Extra. null is a zero item.
func (it *Item) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	return it.decodeValue(d, true)
}

// UnmarshalJSONFrom accepts a mode string or a tool choice object.
func (c *ToolChoice) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	*c = ToolChoice{}
	var s []byte
	if d.PeekKind() == '"' {
		var err error
		c.Mode, err = jsonr.String(d, &s, API)
		return err
	}
	typ := ""
	err := jsonr.Object(d, &s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			typ, err = jsonr.String(d, &s, API)
		case "name":
			c.Name, err = jsonr.String(d, &s, API)
		default:
			err = d.SkipValue()
		}
		return err
	})
	if typ != "function" {
		c.Type = typ
	}
	return err
}
