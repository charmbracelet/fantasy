package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"

	"charm.land/fantasy/v2/internal/jsonr"
)

// The decoders below serve the non-streamed reply, error bodies, and
// server-side or user code calling json.Unmarshal on the wire types. They
// walk tokens by hand like the stream decoder, so this package never
// imports encoding/json/v2 (whose init alone costs ~270 KiB of binary).

func readBool(d *jsontext.Decoder) (bool, error) {
	t, err := d.ReadToken()
	if err != nil {
		return false, err
	}
	switch t.Kind() {
	case 't', 'f':
		return t.Bool(), nil
	case 'n':
		return false, nil
	}
	return false, fmt.Errorf("messages: expected boolean, got %s", t.Kind())
}

// UnmarshalJSONFrom decodes a whole reply.
func (r *Response) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	*r = Response{}
	var s []byte
	return r.decode(d, &s, true, false)
}

// UnmarshalJSONFrom accepts a string as one text block.
func (c *Content) UnmarshalJSONFrom(d *jsontext.Decoder) error {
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
		if err := b.UnmarshalJSONFrom(d); err != nil {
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
	return b.split(v, true)
}

// coldMember decodes the block members only whole replies and requests
// carry; unknown ones go to Extra.
func (b *ContentBlock) coldMember(d *jsontext.Decoder, s *[]byte, name []byte) (err error) {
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
		err = b.Content.UnmarshalJSONFrom(d)
	case "is_error":
		b.IsError, err = readBool(d)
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

func (e *ErrorDetail) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			e.Type, err = jsonr.String(d, s, API)
		case "message":
			e.Message, err = jsonr.String(d, s, API)
		default:
			err = d.SkipValue()
		}
		return err
	})
}
