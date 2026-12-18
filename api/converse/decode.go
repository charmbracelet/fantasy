package converse

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"errors"
	"fmt"
)

// The decoders walk tokens by hand so this package never imports
// encoding/json/v2, whose init alone costs ~270 KiB of binary.

var errTrailing = errors.New("converse: trailing data after the JSON value")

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
		return nil, fmt.Errorf("converse: expected string, got %s", v.Kind())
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

// names are the strings readName returns without allocating.
var names = [...]string{
	RoleAssistant, RoleUser, StopEndTurn, StopToolUse, StopMaxTokens, StopSequence,
	StopContentFiltered, StopGuardrailIntervened, StopContextWindowExceeded,
}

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

// readBytes reads a base64 string (or null) as []byte does in
// encoding/json.
func readBytes(d *jsontext.Decoder, scratch *[]byte) ([]byte, error) {
	b, err := readStr(d, scratch)
	if err != nil || b == nil {
		return nil, err
	}
	out := make([]byte, base64.StdEncoding.DecodedLen(len(b)))
	n, err := base64.StdEncoding.Decode(out, b)
	return out[:n], err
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
	return 0, fmt.Errorf("converse: expected number, got %s", t.Kind())
}

// readRaw returns a copy of the next value.
func readRaw(d *jsontext.Decoder) (jsontext.Value, error) {
	v, err := d.ReadValue()
	if err != nil {
		return nil, err
	}
	return bytes.Clone(v), nil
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
		return fmt.Errorf("converse: expected object, got %s", t.Kind())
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

// extra stores the value of member name in *m, copied.
func extra(d *jsontext.Decoder, m *map[string]jsontext.Value, name []byte) error {
	key := string(name)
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

// decode reads one event payload in a single pass, keeping the members the
// client uses. Type is left as the caller set it.
func (e *StreamEvent) decode(d *jsontext.Decoder, s *[]byte) error {
	typ := e.Type
	*e = StreamEvent{Type: typ}
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "contentBlockIndex":
			var i int64
			i, err = readInt(d)
			e.ContentBlockIndex = int(i)
		case "delta":
			err = e.Delta.decode(d, s)
		case "start":
			err = object(d, s, func(name []byte) error {
				if string(name) != "toolUse" {
					return d.SkipValue()
				}
				return e.Start.ToolUse.decode(d, s)
			})
		case "role":
			e.Role, err = readName(d, s)
		case "stopReason":
			e.StopReason, err = readName(d, s)
		case "additionalModelResponseFields":
			e.AdditionalModelResponseFields, err = readRaw(d)
		case "usage":
			err = e.Usage.decode(d, s)
		case "metrics":
			err = e.Metrics.decode(d, s)
		case "message":
			e.Message, err = readString(d, s)
		default:
			err = d.SkipValue() // "p" is padding against length side channels
		}
		return err
	})
}

//go:noinline
func (x *BlockDelta) decode(d *jsontext.Decoder, s *[]byte) error {
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "text":
			x.Kind = DeltaText
			x.Text, err = readString(d, s)
		case "toolUse":
			x.Kind = DeltaToolUse
			err = object(d, s, func(name []byte) (err error) {
				if string(name) != "input" {
					return d.SkipValue()
				}
				x.ToolUse.Input, err = readString(d, s)
				return err
			})
		case "reasoningContent":
			x.Kind = DeltaReasoning
			r := &x.ReasoningContent
			err = object(d, s, func(name []byte) (err error) {
				switch string(name) {
				case "text":
					r.Text, err = readString(d, s)
				case "signature":
					r.Signature, err = readString(d, s)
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
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "toolUseId":
			t.ToolUseID, err = readString(d, s)
		case "name":
			t.Name, err = readString(d, s)
		case "type":
			t.Type, err = readString(d, s)
		default:
			err = d.SkipValue()
		}
		return err
	})
}

//go:noinline
func (u *Usage) decode(d *jsontext.Decoder, s *[]byte) error {
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "inputTokens":
			u.InputTokens, err = readInt(d)
		case "outputTokens":
			u.OutputTokens, err = readInt(d)
		case "totalTokens":
			u.TotalTokens, err = readInt(d)
		case "cacheReadInputTokens":
			u.CacheReadInputTokens, err = readInt(d)
		case "cacheWriteInputTokens":
			u.CacheWriteInputTokens, err = readInt(d)
		default:
			err = d.SkipValue() // cacheDetails, serverToolUsage, legacy *Count twins
		}
		return err
	})
}

func (m *Metrics) decode(d *jsontext.Decoder, s *[]byte) error {
	return object(d, s, func(name []byte) (err error) {
		if string(name) != "latencyMs" {
			return d.SkipValue()
		}
		m.LatencyMs, err = readInt(d)
		return err
	})
}

// eventDecoder decodes payloads with no per-event setup cost: the
// jsontext decoder reads straight from the eventstream reader's buffer.
type eventDecoder struct {
	bb      bytes.Buffer
	dec     jsontext.Decoder
	scratch []byte
}

func (x *eventDecoder) decode(typ string, data []byte, e *StreamEvent) error {
	// bb aliases data; every string decoded from it is copied before
	// decode returns.
	x.bb = *bytes.NewBuffer(data)
	x.dec.Reset(&x.bb, jsontext.AllowDuplicateNames(true))
	e.Type = typ
	if err := e.decode(&x.dec, &x.scratch); err != nil {
		return err
	}
	if x.dec.PeekKind() != 0 {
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
	return object(d, &s, func(name []byte) (err error) {
		switch string(name) {
		case "output":
			err = object(d, &s, func(name []byte) error {
				if string(name) != "message" {
					return d.SkipValue()
				}
				return r.Output.Message.decode(d, &s)
			})
		case "stopReason":
			r.StopReason, err = readName(d, &s)
		case "usage":
			err = r.Usage.decode(d, &s)
		case "metrics":
			err = r.Metrics.decode(d, &s)
		case "additionalModelResponseFields":
			r.AdditionalModelResponseFields, err = readRaw(d)
		default:
			err = extra(d, &r.Extra, name)
		}
		return err
	})
}

func (m *Message) decode(d *jsontext.Decoder, s *[]byte) error {
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "role":
			m.Role, err = readName(d, s)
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
	return object(d, s, func(name []byte) (err error) {
		switch string(name) {
		case "text":
			b.Text, err = readString(d, s)
		case "toolUse":
			t := new(ToolUseBlock)
			b.ToolUse = t
			err = object(d, s, func(name []byte) (err error) {
				switch string(name) {
				case "toolUseId":
					t.ToolUseID, err = readString(d, s)
				case "name":
					t.Name, err = readString(d, s)
				case "input":
					t.Input, err = readRaw(d)
				case "type":
					t.Type, err = readString(d, s)
				default:
					err = d.SkipValue()
				}
				return err
			})
		case "reasoningContent":
			r := new(ReasoningContentBlock)
			b.ReasoningContent = r
			err = object(d, s, func(name []byte) (err error) {
				switch string(name) {
				case "reasoningText":
					t := new(ReasoningText)
					r.ReasoningText = t
					err = object(d, s, func(name []byte) (err error) {
						switch string(name) {
						case "text":
							t.Text, err = readString(d, s)
						case "signature":
							t.Signature, err = readString(d, s)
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
			err = extra(d, &b.Extra, name)
		}
		return err
	})
}

// awsError is the {"message"} body of a failed request.
func parseMessage(b []byte) string {
	var msg string
	var s []byte
	d := jsontext.NewDecoder(bytes.NewReader(b))
	_ = object(d, &s, func(name []byte) (err error) {
		switch string(name) {
		case "message", "Message":
			msg, err = readString(d, &s)
		default:
			err = d.SkipValue()
		}
		return err
	})
	return msg
}
