package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"

	"charm.land/fantasy/v2/internal/jsonr"
)

// names are the type names readName returns without allocating, the
// per-delta ones first since they are checked in order.
var names = [...]string{
	EventContentBlockDelta, DeltaText, DeltaThinking, DeltaInputJSON, DeltaSignature,
	EventContentBlockStart, EventContentBlockStop, EventMessageStart, EventMessageDelta,
	EventMessageStop, EventPing, EventError,
	BlockText, BlockThinking, BlockRedactedThinking, BlockToolUse,
}

// UnmarshalJSONFrom decodes one stream payload in a single pass, keeping
// only the members the client uses; the rest are skipped.
func (e *StreamEvent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	var scratch []byte
	return e.decode(d, &scratch, false)
}

// capture is Options.CaptureExtra: it copies unmodeled members into
// infoExtra for ResponseInfo.Extra; off skips them unread.
func (e *StreamEvent) decode(d *jsontext.Decoder, s *[]byte, capture bool) error {
	*e = StreamEvent{}
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			e.Type, err = jsonr.Name(d, s, API, names[:])
		case "index":
			var i int64
			i, err = jsonr.Int(d, API)
			e.Index = int(i)
		case "message":
			err = e.Message.decode(d, s, false, capture)
		case "content_block":
			var v jsontext.Value
			if v, err = d.ReadValue(); err == nil {
				err = e.ContentBlock.split(v, false)
			}
		case "delta":
			err = e.Delta.decode(d, s, capture)
		case "usage":
			err = e.Usage.decode(d, s, false, capture)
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
// capture is Options.CaptureExtra: it also copies unmodeled members into
// infoExtra for ResponseInfo.Extra.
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
		case "role":
			r.Role, err = jsonr.Name(d, s, API, names[:])
		case "type":
			r.Type, err = jsonr.Name(d, s, API, names[:])
		case "usage":
			err = r.Usage.decode(d, s, full, capture)
		default:
			if !capture {
				if !full {
					return d.SkipValue()
				}
				switch string(name) {
				case "content":
					err = r.Content.UnmarshalJSONFrom(d)
				case "stop_reason":
					r.StopReason, err = jsonr.Name(d, s, API, names[:])
				case "stop_sequence":
					r.StopSequence, err = jsonr.String(d, s, API)
				default:
					err = jsonr.Extra(d, &r.Extra, name)
				}
				break
			}
			key := string(name)
			if !full {
				switch key {
				case "content", "stop_reason", "stop_sequence":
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
			case "content":
				err = r.Content.UnmarshalJSONFrom(d)
			case "stop_reason":
				r.StopReason, err = jsonr.Name(d, s, API, names[:])
			case "stop_sequence":
				r.StopSequence, err = jsonr.String(d, s, API)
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
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			b.Type, err = jsonr.Name(d, s, API, names[:])
		case "text":
			b.Text, err = jsonr.String(d, s, API)
		case "thinking":
			b.Thinking, err = jsonr.String(d, s, API)
		case "signature":
			b.Signature, err = jsonr.String(d, s, API)
		case "data":
			b.Data, err = jsonr.String(d, s, API)
		case "id":
			b.ID, err = jsonr.String(d, s, API)
		case "name":
			b.Name, err = jsonr.String(d, s, API)
		case "citations":
			// Kept in both passes, so a stream's content_block_start and a
			// whole reply carry a text block's citations the same way.
			err = jsonr.Extra(d, &b.Extra, name)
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
func (x *Delta) decode(d *jsontext.Decoder, s *[]byte, capture bool) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			x.Type, err = jsonr.Name(d, s, API, names[:])
		case "text":
			x.Text, err = jsonr.String(d, s, API)
		case "thinking":
			x.Thinking, err = jsonr.String(d, s, API)
		case "signature":
			x.Signature, err = jsonr.String(d, s, API)
		case "citation":
			x.Citation, err = jsonr.Raw(d)
		case "partial_json":
			x.PartialJSON, err = jsonr.String(d, s, API)
		case "stop_reason":
			x.StopReason, err = jsonr.Name(d, s, API, names[:])
		case "stop_sequence":
			x.StopSequence, err = jsonr.String(d, s, API)
		default:
			if !capture {
				return d.SkipValue()
			}
			key := string(name)
			var v jsontext.Value
			if v, err = d.ReadValue(); err != nil {
				return err
			}
			jsonr.InfoExtraKey(&x.infoExtra, key, v)
		}
		return err
	})
}

// Not inlined: each inlined copy would duplicate the member closure.
//
//go:noinline
func (u *Usage) decode(d *jsontext.Decoder, s *[]byte, full, capture bool) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "input_tokens":
			u.InputTokens, err = jsonr.Int(d, API)
		case "output_tokens":
			u.OutputTokens, err = jsonr.Int(d, API)
		case "cache_creation_input_tokens":
			u.CacheCreationInputTokens, err = jsonr.Int(d, API)
		case "cache_read_input_tokens":
			u.CacheReadInputTokens, err = jsonr.Int(d, API)
		default:
			if !capture {
				if !full {
					return d.SkipValue()
				}
				return jsonr.Extra(d, &u.Extra, name)
			}
			key := string(name)
			var v jsontext.Value
			if v, err = d.ReadValue(); err != nil {
				return err
			}
			if full {
				jsonr.ExtraValueKey(&u.Extra, key, v)
			}
			jsonr.InfoExtraKey(&u.infoExtra, key, v)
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
	capture bool // Options.CaptureExtra
}

func (x *eventDecoder) decode(data []byte, e *StreamEvent) error {
	// bb aliases data without copying; every string decoded from it is copied
	// before decode returns, so nothing outlives the SSE reader's buffer.
	x.bb = *bytes.NewBuffer(data)
	x.dec.Reset(&x.bb, jsontext.AllowDuplicateNames(true))
	if err := e.decode(&x.dec, &x.scratch, x.capture); err != nil {
		return err
	}
	// PeekKind returns 0 both at EOF and before a byte that cannot start a
	// token (x, }, ~, NUL), so it alone would let trailing garbage
	// through. Only io.EOF from the next token means the value was it all.
	if _, err := x.dec.ReadToken(); err != io.EOF {
		return errTrailing
	}
	return nil
}
