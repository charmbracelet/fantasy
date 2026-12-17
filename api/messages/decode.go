package messages

import (
	"bytes"
	"encoding/json/jsontext"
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

// names are the type names readName returns without allocating, the
// per-delta ones first since they are checked in order.
var names = [...]string{
	EventContentBlockDelta, DeltaText, DeltaThinking, DeltaInputJSON, DeltaSignature,
	EventContentBlockStart, EventContentBlockStop, EventMessageStart, EventMessageDelta,
	EventMessageStop, EventPing, EventError,
	BlockText, BlockThinking, BlockRedactedThinking, BlockToolUse,
}

// readName reads a type name, returning a constant for the per-delta and
// per-block names so the hot path does not allocate for them. A scan of
// names is smaller than a switch and as fast with hot names first.
func readName(d *jsontext.Decoder, scratch *[]byte) (string, error) {
	b, err := readStr(d, scratch)
	if err != nil || len(b) == 0 {
		return "", err
	}
	for _, n := range names {
		if string(b) == n {
			return n, nil
		}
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
			err = e.Message.decode(d, s, false)
		case "content_block":
			var v jsontext.Value
			if v, err = d.ReadValue(); err == nil {
				err = e.ContentBlock.split(v, false)
			}
		case "delta":
			err = e.Delta.decode(d, s)
		case "usage":
			err = e.Usage.decode(d, s, false)
		case "error":
			err = e.Error.decode(d, s)
		default:
			err = d.SkipValue()
		}
		return err
	})
}

// decode reads a message. The stream (message_start) wants only the
// header; full also reads content, stop details and unknown members.
// Not inlined: each inlined copy would duplicate the member closure.
//
//go:noinline
func (r *Response) decode(d *jsontext.Decoder, s *[]byte, full bool) error {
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
			err = r.Usage.decode(d, s, full)
		default:
			if !full {
				return d.SkipValue()
			}
			switch string(name) {
			case "content":
				err = r.Content.UnmarshalJSONFrom(d)
			case "stop_reason":
				r.StopReason, err = readName(d, s)
			case "stop_sequence":
				r.StopSequence, err = readString(d, s)
			default:
				err = extra(d, &r.Extra, name)
			}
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

// split reads the block in v the way every path does: opaque types keep
// a copy of v in Raw; the others get their scalar members, and with full
// (whole replies, requests) everything else too. The stream skips input
// because content_block_start always sends it empty. This runs once per
// block, so its own decoder is off the per-delta path.
func (b *ContentBlock) split(v jsontext.Value, full bool) error {
	var s []byte
	d := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	if err := b.members(d, &s, false); err != nil {
		return err
	}
	if opaque(b.Type) {
		if v.Kind() == '{' {
			*b = ContentBlock{Type: b.Type, Raw: bytes.Clone(v)}
		}
		return nil
	}
	if !full {
		return nil
	}
	*b = ContentBlock{} // a second pass, now that the type is known modeled
	d.Reset(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	return b.members(d, &s, true)
}

// members decodes a block's members: the scalar ones the stream needs,
// and with full the rest (see coldMember).
func (b *ContentBlock) members(d *jsontext.Decoder, s *[]byte, full bool) error {
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			b.Type, err = readName(d, s)
		case "text":
			b.Text, err = readString(d, s)
		case "thinking":
			b.Thinking, err = readString(d, s)
		case "signature":
			b.Signature, err = readString(d, s)
		case "data":
			b.Data, err = readString(d, s)
		case "id":
			b.ID, err = readString(d, s)
		case "name":
			b.Name, err = readString(d, s)
		default:
			if !full {
				return d.SkipValue()
			}
			err = b.coldMember(d, s, name)
		}
		return err
	})
}

// Not inlined: each inlined copy would duplicate the member closure.
//
//go:noinline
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

// Not inlined: each inlined copy would duplicate the member closure.
//
//go:noinline
func (u *Usage) decode(d *jsontext.Decoder, s *[]byte, full bool) error {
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
			if !full {
				return d.SkipValue()
			}
			err = extra(d, &u.Extra, name)
		}
		return err
	})
}

var errTrailing = errors.New("messages: trailing data after the JSON value")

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
		return errTrailing
	}
	return nil
}
