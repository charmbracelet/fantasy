package converse

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"

	"charm.land/fantasy/v2/internal/jsonr"
)

// The decoders walk tokens by hand so this package never imports
// encoding/json/v2, whose init alone costs ~270 KiB of binary.

var errTrailing = errors.New("converse: trailing data after the JSON value")

// names are the strings jsonr.Name returns without allocating.
var names = [...]string{
	RoleAssistant, RoleUser, StopEndTurn, StopToolUse, StopMaxTokens, StopSequence,
	StopContentFiltered, StopGuardrailIntervened, StopContextWindowExceeded,
}

// readBytes reads a base64 string (or null) as []byte does in
// encoding/json.
func readBytes(d *jsontext.Decoder, scratch *[]byte) ([]byte, error) {
	b, err := jsonr.Str(d, scratch, API)
	if err != nil || b == nil {
		return nil, err
	}
	out := make([]byte, base64.StdEncoding.DecodedLen(len(b)))
	n, err := base64.StdEncoding.Decode(out, b)
	return out[:n], err
}

// decode reads one event payload in a single pass, keeping the members the
// client uses. Type is left as the caller set it. capture is
// Options.CaptureExtra: it copies unmodeled members into infoExtra for
// ResponseInfo.Extra; off skips them unread.
func (e *StreamEvent) decode(d *jsontext.Decoder, s *[]byte, capture bool) error {
	typ := e.Type
	*e = StreamEvent{Type: typ}
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "contentBlockIndex":
			var i int64
			i, err = jsonr.Int(d, API)
			e.ContentBlockIndex = int(i)
		case "delta":
			err = e.Delta.decode(d, s)
		case "start":
			err = jsonr.Object(d, s, API, func(name []byte) error {
				if string(name) != "toolUse" {
					return d.SkipValue()
				}
				return e.Start.ToolUse.decode(d, s)
			})
		case "role":
			e.Role, err = jsonr.Name(d, s, API, names[:])
		case "stopReason":
			e.StopReason, err = jsonr.Name(d, s, API, names[:])
		case "usage":
			err = e.Usage.decode(d, s)
		case "message":
			e.Message, err = jsonr.String(d, s, API)
		default:
			if !capture {
				return d.SkipValue() // "p" is padding against length side channels
			}
			if string(name) == "p" { // padding against length side channels
				return d.SkipValue()
			}
			key := string(name)
			var v jsontext.Value
			if v, err = d.ReadValue(); err != nil {
				return err
			}
			jsonr.InfoExtraKey(&e.infoExtra, key, v)
		}
		return err
	})
}

//go:noinline
func (x *BlockDelta) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "text":
			x.kind = deltaText
			x.Text, err = jsonr.String(d, s, API)
		case "toolUse":
			x.kind = deltaToolUse
			err = jsonr.Object(d, s, API, func(name []byte) (err error) {
				if string(name) != "input" {
					return d.SkipValue()
				}
				x.ToolUse.Input, err = jsonr.String(d, s, API)
				return err
			})
		case "reasoningContent":
			x.kind = deltaReasoning
			r := &x.ReasoningContent
			err = jsonr.Object(d, s, API, func(name []byte) (err error) {
				switch string(name) {
				case "text":
					r.Text, err = jsonr.String(d, s, API)
				case "signature":
					r.Signature, err = jsonr.String(d, s, API)
				case "redactedContent":
					r.RedactedContent, err = readBytes(d, s)
				default:
					err = d.SkipValue()
				}
				return err
			})
		default:
			err = d.SkipValue() // citation, image, toolResult: not modeled
		}
		return err
	})
}

func (t *ToolUseStart) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "toolUseId":
			t.ToolUseID, err = jsonr.String(d, s, API)
		case "name":
			t.Name, err = jsonr.String(d, s, API)
		case "type":
			t.Type, err = jsonr.String(d, s, API)
		default:
			err = d.SkipValue()
		}
		return err
	})
}

//go:noinline
func (u *Usage) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "inputTokens":
			u.InputTokens, err = jsonr.Int(d, API)
		case "outputTokens":
			u.OutputTokens, err = jsonr.Int(d, API)
		case "totalTokens":
			u.TotalTokens, err = jsonr.Int(d, API)
		case "cacheReadInputTokens":
			u.CacheReadInputTokens, err = jsonr.Int(d, API)
		case "cacheWriteInputTokens":
			u.CacheWriteInputTokens, err = jsonr.Int(d, API)
		default:
			err = d.SkipValue() // cacheDetails, serverToolUsage, legacy *Count twins
		}
		return err
	})
}

// eventDecoder decodes payloads with no per-event setup cost: the
// jsontext decoder reads straight from the eventstream reader's buffer.
type eventDecoder struct {
	bb      bytes.Buffer
	dec     jsontext.Decoder
	scratch []byte
	capture bool // Options.CaptureExtra
}

func (x *eventDecoder) decode(typ string, data []byte, e *StreamEvent) error {
	// bb aliases data; every string decoded from it is copied before
	// decode returns.
	x.bb = *bytes.NewBuffer(data)
	x.dec.Reset(&x.bb, jsontext.AllowDuplicateNames(true))
	e.Type = typ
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

// eventType maps an :event-type header to its constant without
// allocating; unknown types (future events) come back empty.
func eventType(b []byte) string {
	switch string(b) {
	case EventContentBlockDelta:
		return EventContentBlockDelta
	case EventContentBlockStart:
		return EventContentBlockStart
	case EventContentBlockStop:
		return EventContentBlockStop
	case EventMessageStart:
		return EventMessageStart
	case EventMessageStop:
		return EventMessageStop
	case EventMetadata:
		return EventMetadata
	}
	return ""
}

// UnmarshalJSONFrom decodes a whole non-streamed reply. Content blocks
// keep text, toolUse and reasoningContent; other members go to Extra.
func (r *Response) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	*r = Response{}
	var s []byte
	return jsonr.Object(d, &s, API, func(name []byte) (err error) {
		switch string(name) {
		case "output":
			err = jsonr.Object(d, &s, API, func(name []byte) error {
				if string(name) != "message" {
					return d.SkipValue()
				}
				return r.Output.Message.decode(d, &s)
			})
		case "stopReason":
			r.StopReason, err = jsonr.Name(d, &s, API, names[:])
		case "usage":
			err = r.Usage.decode(d, &s)
		default:
			err = jsonr.Extra(d, &r.Extra, name)
		}
		return err
	})
}

func (m *Message) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "role":
			m.Role, err = jsonr.Name(d, s, API, names[:])
		case "content":
			if d.PeekKind() == 'n' {
				return d.SkipValue()
			}
			if _, err = d.ReadToken(); err != nil {
				return err
			}
			m.Content = []ContentBlock{}
			for d.PeekKind() != ']' {
				var b ContentBlock
				if err := b.decodeReply(d, s); err != nil {
					return err
				}
				m.Content = append(m.Content, b)
			}
			_, err = d.ReadToken()
		default:
			err = d.SkipValue()
		}
		return err
	})
}

func (b *ContentBlock) decodeReply(d *jsontext.Decoder, s *[]byte) error {
	if k := d.PeekKind(); k != '{' {
		return fmt.Errorf("converse: content block must be an object, got %s", k)
	}
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "text":
			b.Text, err = jsonr.String(d, s, API)
		case "toolUse":
			t := new(ToolUseBlock)
			b.ToolUse = t
			err = jsonr.Object(d, s, API, func(name []byte) (err error) {
				switch string(name) {
				case "toolUseId":
					t.ToolUseID, err = jsonr.String(d, s, API)
				case "name":
					t.Name, err = jsonr.String(d, s, API)
				case "input":
					t.Input, err = jsonr.Raw(d)
				case "type":
					t.Type, err = jsonr.String(d, s, API)
				default:
					err = d.SkipValue()
				}
				return err
			})
		case "reasoningContent":
			r := new(ReasoningContentBlock)
			b.ReasoningContent = r
			err = jsonr.Object(d, s, API, func(name []byte) (err error) {
				switch string(name) {
				case "reasoningText":
					t := new(ReasoningText)
					r.ReasoningText = t
					err = jsonr.Object(d, s, API, func(name []byte) (err error) {
						switch string(name) {
						case "text":
							t.Text, err = jsonr.String(d, s, API)
						case "signature":
							t.Signature, err = jsonr.String(d, s, API)
						default:
							err = d.SkipValue()
						}
						return err
					})
				case "redactedContent":
					r.RedactedContent, err = readBytes(d, s)
				default:
					err = d.SkipValue()
				}
				return err
			})
		default:
			err = jsonr.Extra(d, &b.Extra, name)
		}
		return err
	})
}

// awsError is the {"message"} body of a failed request.
func parseMessage(b []byte) string {
	var msg string
	var s []byte
	d := jsontext.NewDecoder(bytes.NewReader(b))
	_ = jsonr.Object(d, &s, API, func(name []byte) (err error) {
		switch string(name) {
		case "message", "Message":
			msg, err = jsonr.String(d, &s, API)
		default:
			err = d.SkipValue()
		}
		return err
	})
	return msg
}
