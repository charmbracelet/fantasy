package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
)

// The decoders below serve the non-streamed reply, error bodies, and
// server-side or user code calling json.Unmarshal on the wire types. They
// walk tokens by hand like the stream decoder, so this package never
// imports encoding/json/v2 (whose init alone costs ~270 KiB of binary).

// extra stores the value of member name in *m, copied.
func extra(d *jsontext.Decoder, m *map[string]jsontext.Value, name []byte) error {
	key := string(name) // name is invalid after the next read
	v, err := d.ReadValue()
	if err != nil {
		return err
	}
	if *m == nil {
		*m = make(map[string]jsontext.Value)
	}
	(*m)[key] = bytes.Clone(v)
	return nil
}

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

// readRaw returns a copy of the next value, or nil for null.
func readRaw(d *jsontext.Decoder) (jsontext.Value, error) {
	v, err := d.ReadValue()
	if err != nil || v.Kind() == 'n' {
		return nil, err
	}
	return bytes.Clone(v), nil
}

// UnmarshalJSONFrom decodes a whole reply.
func (r *Response) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	*r = Response{}
	var s []byte
	return r.decode(d, &s, true)
}

// UnmarshalJSONFrom accepts a string as one text block.
func (c *Content) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	switch d.PeekKind() {
	case '"':
		var s []byte
		text, err := readString(d, &s)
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
// stream: unmodeled types keep their JSON in Raw.
func (b *ContentBlock) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	v, err := d.ReadValue()
	if err != nil {
		return err
	}
	*b = ContentBlock{}
	if v.Kind() != '{' {
		return fmt.Errorf("messages: content block must be an object, got %s", v.Kind())
	}
	var s []byte
	vd := jsontext.NewDecoder(bytes.NewReader(v))
	typ, err := blockType(vd, &s)
	if err != nil {
		return err
	}
	if opaque(typ) {
		*b = ContentBlock{Type: typ, Raw: bytes.Clone(v)}
		return nil
	}
	vd.Reset(bytes.NewReader(v))
	return object(vd, &s, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			b.Type, err = readName(vd, &s)
		case "text":
			b.Text, err = readString(vd, &s)
		case "source":
			b.Source = new(Source)
			err = b.Source.decode(vd, &s)
		case "title":
			b.Title, err = readString(vd, &s)
		case "context":
			b.Context, err = readString(vd, &s)
		case "thinking":
			b.Thinking, err = readString(vd, &s)
		case "signature":
			b.Signature, err = readString(vd, &s)
		case "data":
			b.Data, err = readString(vd, &s)
		case "id":
			b.ID, err = readString(vd, &s)
		case "name":
			b.Name, err = readString(vd, &s)
		case "input":
			b.Input, err = readRaw(vd)
		case "tool_use_id":
			b.ToolUseID, err = readString(vd, &s)
		case "content":
			err = b.Content.UnmarshalJSONFrom(vd)
		case "is_error":
			b.IsError, err = readBool(vd)
		case "cache_control":
			if vd.PeekKind() == 'n' {
				return vd.SkipValue()
			}
			b.CacheControl = new(CacheControl)
			err = object(vd, &s, func(name []byte) (err error) {
				switch string(name) {
				case "type":
					b.CacheControl.Type, err = readString(vd, &s)
				case "ttl":
					b.CacheControl.TTL, err = readString(vd, &s)
				default:
					err = vd.SkipValue()
				}
				return err
			})
		default:
			err = extra(vd, &b.Extra, name)
		}
		return err
	})
}

// blockType returns the type member of the object d is positioned at.
func blockType(d *jsontext.Decoder, s *[]byte) (typ string, err error) {
	err = object(d, s, func(name []byte) (err error) {
		if string(name) == "type" {
			typ, err = readName(d, s)
			return err
		}
		return d.SkipValue()
	})
	return typ, err
}

func (src *Source) decode(d *jsontext.Decoder, s *[]byte) error {
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			src.Type, err = readString(d, s)
		case "media_type":
			src.MediaType, err = readString(d, s)
		case "data":
			src.Data, err = readString(d, s)
		case "url":
			src.URL, err = readString(d, s)
		default:
			err = extra(d, &src.Extra, name)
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
	_ = object(d, &s, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			e.Type, err = readString(d, &s)
		case "request_id":
			e.RequestID, err = readString(d, &s)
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
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			e.Type, err = readString(d, s)
		case "message":
			e.Message, err = readString(d, s)
		default:
			err = d.SkipValue()
		}
		return err
	})
}
