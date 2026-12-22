package bedrock

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json/jsontext"
	"errors"
	"io"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/eventstream"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// decoder reads an InvokeModelWithResponseStream body and yields the
// Anthropic JSON events inside it, or, in raw mode, any eventstream body's
// event payloads as they are (ConverseStream, whose payloads are the
// events themselves). Data and Event are only valid until the next call to
// Next.
type decoder struct {
	f     eventstream.Reader
	rd    bytes.Reader
	dec   jsontext.Decoder
	quote []byte
	data  []byte
	err   error
	raw   bool   // payloads are the events (Converse), not base64 chunks
	event []byte // :event-type, in raw mode
	api   string // the wire API, reported on errors
}

var _ sse.Source = (*decoder)(nil)

// newDecoder returns a decoder over an application/vnd.amazon.eventstream
// body whose errors report api.
func newDecoder(r io.Reader, api string) *decoder {
	return &decoder{f: eventstream.Reader{R: r}, api: api}
}

// Data is the current event's JSON.
func (d *decoder) Data() []byte { return d.data }

// Event is the :event-type header in raw mode. Otherwise it is the
// event's "type" when it leads the object, as Anthropic always sends it,
// and empty otherwise.
func (d *decoder) Event() []byte {
	if d.raw {
		return d.event
	}
	const prefix = `{"type":"`
	if !bytes.HasPrefix(d.data, []byte(prefix)) {
		return nil
	}
	t := d.data[len(prefix):]
	if i := bytes.IndexByte(t, '"'); i >= 0 {
		return t[:i]
	}
	return nil
}

// Err is the error that stopped Next as a *fantasy.Error, or nil at a
// clean end of stream.
func (d *decoder) Err() error { return d.err }

// Next advances to the next chunk event (every event, in raw mode). Other event types are skipped; exceptions end the
// stream with an error.
func (d *decoder) Next() bool {
	if d.raw {
		d.data, d.event = nil, nil // they alias the frame buffer
	} else {
		d.data = d.data[:0]
	}
	for d.err == nil {
		if !d.f.Next() {
			d.err = frameError(d.api, d.f.Err)
			return false
		}
		switch string(d.f.Header(":message-type")) {
		case "event":
			if d.raw {
				d.data, d.event = d.f.Payload, d.f.Header(":event-type")
				return true
			}
			if string(d.f.Header(":event-type")) != "chunk" {
				continue
			}
			if err := d.chunk(d.f.Payload); err != nil {
				d.err = &fantasy.Error{Kind: fantasy.ErrTransient, API: d.api, Message: "bad chunk payload", Body: bytes.Clone(d.f.Payload), Cause: err}
				return false
			}
			return true
		case "exception":
			d.err = exceptionError(d.api, string(d.f.Header(":exception-type")), d.f.Payload)
		case "error":
			code, msg := string(d.f.Header(":error-code")), string(d.f.Header(":error-message"))
			d.err = &fantasy.Error{Kind: exceptionKind(code, msg), API: d.api, Code: code, Message: cmp.Or(msg, streamErrorMessage)}
		default:
			d.err = &fantasy.Error{Kind: fantasy.ErrTransient, API: d.api, Message: "eventstream message without :message-type", Cause: eventstream.ErrFrame}
		}
	}
	return false
}

// chunk base64-decodes the "bytes" member of {"bytes":"...","p":"..."}
// into d.data; "p" is padding Bedrock adds against length side channels.
func (d *decoder) chunk(payload []byte) error {
	if src, ok := fastChunk(payload); ok && d.fast64(src) {
		return nil
	}
	d.rd.Reset(payload)
	d.dec.Reset(&d.rd)
	if tok, err := d.dec.ReadToken(); err != nil {
		return err
	} else if tok.Kind() != '{' {
		return eventstream.ErrFrame
	}
	found := false
	for d.dec.PeekKind() == '"' {
		key, err := d.dec.ReadValue()
		if err != nil {
			return err
		}
		if string(key) != `"bytes"` {
			if err := d.dec.SkipValue(); err != nil {
				return err
			}
			continue
		}
		v, err := d.dec.ReadValue()
		if err != nil {
			return err
		}
		if len(v) < 2 || v[0] != '"' {
			return eventstream.ErrFrame
		}
		src := v[1 : len(v)-1]
		if bytes.IndexByte(src, '\\') >= 0 {
			if d.quote, err = jsontext.AppendUnquote(d.quote[:0], v); err != nil {
				return err
			}
			src = d.quote
		}
		if err := d.decode64(src); err != nil {
			return err
		}
		found = true
	}
	if _, err := d.dec.ReadToken(); err != nil {
		return err
	}
	if _, err := d.dec.ReadToken(); err != io.EOF || !found {
		return eventstream.ErrFrame // bytes after the object, or no "bytes" in it
	}
	return nil
}

func (d *decoder) decode64(src []byte) error {
	n := base64.StdEncoding.DecodedLen(len(src))
	if cap(d.data) < n {
		d.data = make([]byte, n)
	}
	n, err := base64.StdEncoding.Decode(d.data[:n], src)
	d.data = d.data[:n]
	return err
}

// fast64 decodes src, the raw bytes between the quotes, when that is what
// the JSON path would decode too. Decode accepts only the alphabet, '='
// and the line breaks it skips, and a raw line break is invalid JSON, so
// a clean decode without one means src was a plain base64 string. Any
// other input goes the general way, which fails as it always has.
func (d *decoder) fast64(src []byte) bool {
	if bytes.IndexByte(src, '\n') >= 0 || bytes.IndexByte(src, '\r') >= 0 {
		return false
	}
	return d.decode64(src) == nil
}

// fastChunk matches the exact shape Bedrock sends,
// {"bytes":"<string>","p":"<alphanumeric padding>"}, without a JSON
// decoder; the string's bytes are checked by fast64, and anything else
// takes the general path.
func fastChunk(b []byte) ([]byte, bool) {
	const pre, pad = `{"bytes":"`, `,"p":"`
	if !bytes.HasPrefix(b, []byte(pre)) {
		return nil, false
	}
	b = b[len(pre):]
	i := bytes.IndexByte(b, '"')
	if i < 0 {
		return nil, false
	}
	src, rest := b[:i], b[i:]
	if string(rest) == `"}` {
		return src, true
	}
	if len(rest) < 1+len(pad)+2 || !bytes.HasPrefix(rest[1:], []byte(pad)) || !bytes.HasSuffix(rest, []byte(`"}`)) {
		return nil, false
	}
	for _, c := range rest[1+len(pad) : len(rest)-2] {
		if !alnum(c) {
			return nil, false
		}
	}
	return src, true
}

// alnum is [A-Za-z0-9] in two unsigned compares.
func alnum(c byte) bool { return (c|0x20)-'a' < 26 || c-'0' < 10 }

func frameError(api string, err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	if errors.Is(err, eventstream.ErrPreludeCRC) || errors.Is(err, eventstream.ErrMessageCRC) || errors.Is(err, eventstream.ErrFrame) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &fantasy.Error{Kind: fantasy.ErrTransient, API: api, Cause: err}
	}
	return transport.NetError(api, err)
}
