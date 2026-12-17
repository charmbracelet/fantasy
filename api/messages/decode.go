package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
)

// readStr reads a string (or null) and returns its unescaped bytes. They
// alias the decoder or scratch and are valid only until the next read.
func readStr(d *jsontext.Decoder, scratch *[]byte) ([]byte, error) {
	v, err := d.ReadValue()
	if err != nil {
		return nil, err
	}
	switch v.Kind() {
	case '"':
	case 'n':
		return nil, nil
	default:
		return nil, fmt.Errorf("messages: expected string, got %s", v.Kind())
	}
	if bytes.IndexByte(v, '\\') < 0 {
		return v[1 : len(v)-1], nil
	}
	*scratch, err = jsontext.AppendUnquote((*scratch)[:0], v)
	return *scratch, err
}

func readString(d *jsontext.Decoder, scratch *[]byte) (string, error) {
	b, err := readStr(d, scratch)
	if len(b) == 0 {
		return "", err
	}
	return string(b), err
}

// readName reads a type name, returning a constant when it is known so
// the hot path does not allocate for it.
func readName(d *jsontext.Decoder, scratch *[]byte) (string, error) {
	b, err := readStr(d, scratch)
	if err != nil {
		return "", err
	}
	switch string(b) {
	case "":
		return "", nil
	case EventContentBlockDelta:
		return EventContentBlockDelta, nil
	case DeltaText:
		return DeltaText, nil
	case DeltaThinking:
		return DeltaThinking, nil
	case DeltaInputJSON:
		return DeltaInputJSON, nil
	case DeltaSignature:
		return DeltaSignature, nil
	case EventContentBlockStart:
		return EventContentBlockStart, nil
	case EventContentBlockStop:
		return EventContentBlockStop, nil
	case EventMessageStart:
		return EventMessageStart, nil
	case EventMessageDelta:
		return EventMessageDelta, nil
	case EventMessageStop:
		return EventMessageStop, nil
	case EventPing:
		return EventPing, nil
	case EventError:
		return EventError, nil
	case BlockText:
		return BlockText, nil
	case BlockThinking:
		return BlockThinking, nil
	case BlockRedactedThinking:
		return BlockRedactedThinking, nil
	case BlockToolUse:
		return BlockToolUse, nil
	case "message":
		return "message", nil
	case "assistant":
		return "assistant", nil
	}
	return string(b), nil
}

func readInt(d *jsontext.Decoder) (int64, error) {
	t, err := d.ReadToken()
	if err != nil {
		return 0, err
	}
	switch t.Kind() {
	case '0':
		return t.Int()
	case 'n':
		return 0, nil
	}
	return 0, fmt.Errorf("messages: expected number, got %s", t.Kind())
}

// object walks the members of the next object, calling f with each name;
// f must consume the value. name is valid only until f's first read.
func object(d *jsontext.Decoder, scratch *[]byte, f func(name []byte) error) error {
	t, err := d.ReadToken()
	if err != nil {
		return err
	}
	switch t.Kind() {
	case '{':
	case 'n':
		return nil
	default:
		return fmt.Errorf("messages: expected object, got %s", t.Kind())
	}
	for d.PeekKind() != '}' {
		name, err := readStr(d, scratch)
		if err != nil {
			return err
		}
		if err := f(name); err != nil {
			return err
		}
	}
	_, err = d.ReadToken()
	return err
}

// UnmarshalJSONFrom decodes one stream payload in a single pass, keeping
// only the members the client uses; the rest are skipped.
func (e *StreamEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	var scratch []byte
	return e.decode(d, &scratch)
}

func (e *StreamEvent) decode(d *jsontext.Decoder, s *[]byte) error {
	*e = StreamEvent{}
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			e.Type, err = readName(d, s)
		case "index":
			var i int64
			i, err = readInt(d)
			e.Index = int(i)
		case "message":
			err = e.Message.decode(d, s)
		case "content_block":
			var v jsontext.Value
			if v, err = d.ReadValue(); err == nil {
				err = e.ContentBlock.split(v)
			}
		case "delta":
			err = e.Delta.decode(d, s)
		case "usage":
			err = e.Usage.decode(d, s)
		case "error":
			err = object(d, s, func(name []byte) (err error) {
				switch string(name) {
				case "type":
					e.Error.Type, err = readString(d, s)
				case "message":
					e.Error.Message, err = readString(d, s)
				default:
					err = d.SkipValue()
				}
				return err
			})
		default:
			err = d.SkipValue()
		}
		return err
	})
}

// decode reads the message_start header: id, model and usage.
func (r *Response) decode(d *jsontext.Decoder, s *[]byte) error {
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "id":
			r.ID, err = readString(d, s)
		case "model":
			r.Model, err = readString(d, s)
		case "role":
			r.Role, err = readName(d, s)
		case "type":
			r.Type, err = readName(d, s)
		case "usage":
			err = r.Usage.decode(d, s)
		default:
			err = d.SkipValue()
		}
		return err
	})
}

// opaque reports whether blocks of type typ are kept verbatim in Raw. It is
// the one place that decides what this package models: the client's part
// types plus the request-only blocks a server decodes. Everything else
// (server tool use and results, future types) is replayed byte for byte.
func opaque(typ string) bool {
	switch typ {
	case BlockText, BlockThinking, BlockRedactedThinking, BlockToolUse,
		BlockImage, BlockDocument, BlockToolResult:
		return false
	}
	return true
}

// split reads the block in v: opaque types keep a copy of v in Raw, the
// others get their scalar members. Input is skipped because
// content_block_start always sends it empty; the cold path fills it in.
// This runs once per block, so its own decoder is off the per-delta path.
func (b *ContentBlock) split(v jsontext.Value) error {
	var s []byte
	d := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	err := object(d, &s, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			b.Type, err = readName(d, &s)
		case "text":
			b.Text, err = readString(d, &s)
		case "thinking":
			b.Thinking, err = readString(d, &s)
		case "signature":
			b.Signature, err = readString(d, &s)
		case "data":
			b.Data, err = readString(d, &s)
		case "id":
			b.ID, err = readString(d, &s)
		case "name":
			b.Name, err = readString(d, &s)
		default:
			err = d.SkipValue()
		}
		return err
	})
	if err != nil {
		return err
	}
	if opaque(b.Type) && v.Kind() == '{' {
		*b = ContentBlock{Type: b.Type, Raw: bytes.Clone(v)}
	}
	return nil
}

func (x *Delta) decode(d *jsontext.Decoder, s *[]byte) error {
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			x.Type, err = readName(d, s)
		case "text":
			x.Text, err = readString(d, s)
		case "thinking":
			x.Thinking, err = readString(d, s)
		case "signature":
			x.Signature, err = readString(d, s)
		case "partial_json":
			x.PartialJSON, err = readString(d, s)
		case "stop_reason":
			x.StopReason, err = readName(d, s)
		case "stop_sequence":
			x.StopSequence, err = readString(d, s)
		default:
			err = d.SkipValue()
		}
		return err
	})
}

func (u *Usage) decode(d *jsontext.Decoder, s *[]byte) error {
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "input_tokens":
			u.InputTokens, err = readInt(d)
		case "output_tokens":
			u.OutputTokens, err = readInt(d)
		case "cache_creation_input_tokens":
			u.CacheCreationInputTokens, err = readInt(d)
		case "cache_read_input_tokens":
			u.CacheReadInputTokens, err = readInt(d)
		default:
			err = d.SkipValue()
		}
		return err
	})
}

// eventDecoder decodes stream payloads with no per-event setup cost: the
// jsontext decoder reads straight from the SSE reader's buffer.
type eventDecoder struct {
	bb      bytes.Buffer
	dec     jsontext.Decoder
	scratch []byte
}

func (x *eventDecoder) decode(data []byte, e *StreamEvent) error {
	// bb aliases data without copying; every string decoded from it is copied
	// before decode returns, so nothing outlives the SSE reader's buffer.
	x.bb = *bytes.NewBuffer(data)
	x.dec.Reset(&x.bb, jsontext.AllowDuplicateNames(true))
	if err := e.decode(&x.dec, &x.scratch); err != nil {
		return err
	}
	if x.dec.PeekKind() != 0 {
		return errors.New("messages: trailing data after event")
	}
	return nil
}

// blockFields is ContentBlock without its methods, for reflective decoding.
type blockFields ContentBlock

// UnmarshalJSONFrom decodes a block with the same split as the stream;
// modeled types are then decoded in full.
func (b *ContentBlock) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	v, err := d.ReadValue()
	if err != nil {
		return err
	}
	*b = ContentBlock{}
	if err := b.split(v); err != nil || b.Raw != nil {
		return err
	}
	*b = ContentBlock{}
	return json.Unmarshal(v, (*blockFields)(b))
}

// UnmarshalJSONFrom accepts a string as one text block.
func (c *Content) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	switch d.PeekKind() {
	case '"':
		var scratch []byte
		text, err := readString(d, &scratch)
		*c = Content{{Type: BlockText, Text: text}}
		return err
	case 'n':
		*c = nil
		return d.SkipValue()
	}
	var blocks []ContentBlock
	if err := json.UnmarshalDecode(d, &blocks); err != nil {
		return err
	}
	*c = blocks
	return nil
}
