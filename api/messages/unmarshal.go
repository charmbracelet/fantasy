package messages

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"fmt"
	"strconv"

	"charm.land/fantasy/v2/internal/jsonr"
)

// The decoders below serve the non-streamed reply, error bodies, and
// server-side or user code calling json.Unmarshal on the wire types. They
// walk tokens by hand like the stream decoder, so this package never
// imports encoding/json/v2 (whose init alone costs ~270 KiB of binary).

// UnmarshalJSONFrom decodes a whole reply.
func (r *Response) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	*r = Response{}
	var s []byte
	return r.decode(d, &s, true, false)
}

// maxContentNesting bounds how deep a content block may nest another
// content inside itself. The API nests one level (a tool_result's
// content); anything deeper is a hostile or broken body and refused
// instead of decoded recursively without limit.
const maxContentNesting = 4

// UnmarshalJSONFrom accepts a string as one text block.
func (c *Content) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	return c.decodeContent(d, 0)
}

// decodeContent reads a Content at nesting depth: 0 at a message's
// content, 1 inside a tool_result, and so on. Deeper than
// maxContentNesting is refused with ErrInvalidRequest.
func (c *Content) decodeContent(d *jsontext.Decoder, depth int) error {
	if depth > maxContentNesting {
		return invalid("content", "content may not nest deeper than "+strconv.Itoa(maxContentNesting)+" levels")
	}
	switch d.PeekKind() {
	case '"':
		var s []byte
		text, err := jsonr.String(d, &s, API)
		*c = Content{{Type: BlockText, Text: text}}
		return err
	case 'n':
		*c = nil
		return d.SkipValue()
	case '[':
	default:
		return fmt.Errorf("messages: content must be a string or an array, got %s", d.PeekKind())
	}
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	blocks := Content{}
	for d.PeekKind() != ']' {
		var b ContentBlock
		if err := b.decodeBlock(d, depth); err != nil {
			return err
		}
		blocks = append(blocks, b)
	}
	*c = blocks
	_, err := d.ReadToken()
	return err
}

// UnmarshalJSONFrom decodes a block with the same opaque rule as the
// stream: unmodeled types keep their JSON in Raw. null is a zero block.
func (b *ContentBlock) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	return b.decodeBlock(d, 0)
}

// decodeBlock reads one block of a Content at nesting depth (see
// decodeContent).
func (b *ContentBlock) decodeBlock(d *jsontext.Decoder, depth int) error {
	v, err := d.ReadValue()
	if err != nil {
		return err
	}
	*b = ContentBlock{}
	if v.Kind() == 'n' {
		return nil
	}
	if v.Kind() != '{' {
		return fmt.Errorf("messages: content block must be an object, got %s", v.Kind())
	}
	return b.split(v, true, depth)
}

// coldMember decodes the block members only whole replies and requests
// carry; unknown ones go to Extra.
func (b *ContentBlock) coldMember(d *jsontext.Decoder, s *[]byte, name []byte, depth int) (err error) {
	switch string(name) {
	case "source":
		if d.PeekKind() == 'n' {
			return d.SkipValue() // a nil pointer, as reflection leaves it
		}
		b.Source = new(Source)
		err = b.Source.decode(d, s)
	case "title":
		b.Title, err = jsonr.String(d, s, API)
	case "context":
		b.Context, err = jsonr.String(d, s, API)
	case "input":
		b.Input, err = jsonr.Raw(d)
	case "tool_use_id":
		b.ToolUseID, err = jsonr.String(d, s, API)
	case "content":
		err = b.Content.decodeContent(d, depth+1)
	case "is_error":
		b.IsError, err = jsonr.Bool(d, API)
	case "cache_control":
		if d.PeekKind() == 'n' {
			return d.SkipValue()
		}
		b.CacheControl = new(CacheControl)
		err = jsonr.Object(d, s, API, func(name []byte) (err error) {
			switch string(name) {
			case "type":
				b.CacheControl.Type, err = jsonr.String(d, s, API)
			case "ttl":
				b.CacheControl.TTL, err = jsonr.String(d, s, API)
			default:
				err = d.SkipValue()
			}
			return err
		})
	default:
		err = jsonr.Extra(d, &b.Extra, name)
	}
	return err
}

func (src *Source) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			src.Type, err = jsonr.String(d, s, API)
		case "media_type":
			src.MediaType, err = jsonr.String(d, s, API)
		case "data":
			src.Data, err = jsonr.String(d, s, API)
		case "url":
			src.URL, err = jsonr.String(d, s, API)
		default:
			err = jsonr.Extra(d, &src.Extra, name)
		}
		return err
	})
}

// parseError reads an error body. Foreign bodies (proxy HTML) leave it
// partly or wholly empty.
func parseError(b []byte) ErrorResponse {
	var e ErrorResponse
	var s []byte
	d := jsontext.NewDecoder(bytes.NewReader(b))
	_ = jsonr.Object(d, &s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			e.Type, err = jsonr.String(d, &s, API)
		case "request_id":
			e.RequestID, err = jsonr.String(d, &s, API)
		case "error":
			err = e.Error.decode(d, &s)
		default:
			err = d.SkipValue()
		}
		return err
	})
	return e
}

func (e *ErrorDetail) decode(d *jsontext.Decoder, s *[]byte) (err error) {
	if d.PeekKind() == '"' { // some servers send the error as a bare string
		e.Message, err = jsonr.String(d, s, API)
		return err
	}
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			e.Type, err = jsonr.String(d, s, API)
		case "message":
			e.Message, err = jsonr.String(d, s, API)
		case "code":
			var v jsontext.Value
			v, err = d.ReadValue()
			if len(v) > 1 && v[0] == '"' { // "429" is the status too
				v = v[1 : len(v)-1]
			}
			e.code = string(v)
		case "detail": // FastAPI's, a message only as a string
			if d.PeekKind() != '"' {
				return d.SkipValue()
			}
			var detail string
			detail, err = jsonr.String(d, s, API)
			e.Message = cmp.Or(e.Message, detail)
		default:
			err = d.SkipValue()
		}
		return err
	})
}
