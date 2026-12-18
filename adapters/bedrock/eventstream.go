package bedrock

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/jsontext"
	"errors"
	"hash/crc32"
	"io"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// API is the name reported on Bedrock errors.
const API = "bedrock"

const (
	preludeLen = 12 // total length, headers length, prelude CRC
	minMessage = preludeLen + 4
	// MaxMessage bounds one eventstream message; Bedrock chunks are a few KiB.
	MaxMessage = 16 << 20
)

var (
	ErrPreludeCRC = errors.New("eventstream: prelude checksum mismatch")
	ErrMessageCRC = errors.New("eventstream: message checksum mismatch")
	ErrFrame      = errors.New("eventstream: malformed frame")
)

// Header value types from the eventstream spec.
const (
	typeTrue = iota
	typeFalse
	typeByte
	typeInt16
	typeInt32
	typeInt64
	typeBytes
	typeString
	typeTimestamp
	typeUUID
)

type header struct {
	name  []byte
	typ   byte
	value []byte // raw value; length prefix stripped for bytes and strings
}

// frames reads raw eventstream messages, reusing one buffer.
type frames struct {
	r       io.Reader
	buf     []byte
	headers []header
	payload []byte
	err     error
}

func (f *frames) next() bool {
	if f.err != nil {
		return false
	}
	if cap(f.buf) < preludeLen {
		f.buf = make([]byte, 4<<10)
	}
	b := f.buf[:preludeLen]
	if n, err := io.ReadFull(f.r, b); err != nil {
		if n > 0 && errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		f.err = err
		return false
	}
	total := binary.BigEndian.Uint32(b)
	hlen := binary.BigEndian.Uint32(b[4:])
	if crc32.ChecksumIEEE(b[:8]) != binary.BigEndian.Uint32(b[8:]) {
		f.err = ErrPreludeCRC
		return false
	}
	if total < minMessage || total > MaxMessage || hlen > total-minMessage {
		f.err = ErrFrame
		return false
	}
	if uint32(cap(f.buf)) < total {
		nb := make([]byte, total)
		copy(nb, b)
		f.buf = nb
	}
	b = f.buf[:total]
	if _, err := io.ReadFull(f.r, b[preludeLen:]); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		f.err = err
		return false
	}
	if crc32.ChecksumIEEE(b[:total-4]) != binary.BigEndian.Uint32(b[total-4:]) {
		f.err = ErrMessageCRC
		return false
	}
	end := preludeLen + hlen
	f.headers, f.err = parseHeaders(f.headers[:0], b[preludeLen:end])
	f.payload = b[end : total-4]
	return f.err == nil
}

// header returns the value of the named header, or nil.
func (f *frames) header(name string) []byte {
	for i := range f.headers {
		if string(f.headers[i].name) == name {
			return f.headers[i].value
		}
	}
	return nil
}

func parseHeaders(dst []header, b []byte) ([]header, error) {
	for len(b) > 0 {
		n := int(b[0])
		if len(b) < 2+n {
			return dst, ErrFrame
		}
		h := header{name: b[1 : 1+n], typ: b[1+n]}
		b = b[2+n:]
		var size int
		switch h.typ {
		case typeTrue, typeFalse:
		case typeByte:
			size = 1
		case typeInt16:
			size = 2
		case typeInt32:
			size = 4
		case typeInt64, typeTimestamp:
			size = 8
		case typeUUID:
			size = 16
		case typeBytes, typeString:
			if len(b) < 2 {
				return dst, ErrFrame
			}
			size = 2 + int(binary.BigEndian.Uint16(b))
		default:
			return dst, ErrFrame
		}
		if len(b) < size {
			return dst, ErrFrame
		}
		h.value = b[:size]
		if h.typ == typeBytes || h.typ == typeString {
			h.value = h.value[2:]
		}
		dst = append(dst, h)
		b = b[size:]
	}
	return dst, nil
}

// Decoder reads an InvokeModelWithResponseStream body and yields the
// Anthropic JSON events inside it, or, from NewEventDecoder, any
// eventstream body's event payloads as they are. Data and Event are only
// valid until the next call to Next.
type Decoder struct {
	f     frames
	rd    bytes.Reader
	dec   jsontext.Decoder
	quote []byte
	data  []byte
	err   error
	raw   bool   // payloads are the events (Converse), not base64 chunks
	event []byte // :event-type, in raw mode
	api   string // reported on errors instead of API; empty means API
}

var _ sse.Source = (*Decoder)(nil)

// NewDecoder returns a Decoder over an application/vnd.amazon.eventstream
// body. Its signature matches the api packages' Adapter.Events hook.
func NewDecoder(r io.Reader) *Decoder { return &Decoder{f: frames{r: r}} }

// NewEventDecoder returns a Decoder that yields every event message's
// payload unchanged, with Event the :event-type header: the framing of
// ConverseStream, whose payloads are the events themselves.
func NewEventDecoder(r io.Reader) *Decoder { return &Decoder{f: frames{r: r}, raw: true} }

// Data is the current event's JSON.
func (d *Decoder) Data() []byte { return d.data }

// Event is the :event-type header from NewEventDecoder. From NewDecoder it
// is the event's "type" when it leads the object, as Anthropic always
// sends it, and empty otherwise.
func (d *Decoder) Event() []byte {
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
func (d *Decoder) Err() error {
	if fe, ok := d.err.(*fantasy.Error); ok && d.api != "" && fe.API == API {
		fe.API = d.api
	}
	return d.err
}

// Next advances to the next chunk event (every event, from
// NewEventDecoder). Other event types are skipped; exceptions end the
// stream with an error.
func (d *Decoder) Next() bool {
	if d.raw {
		d.data, d.event = nil, nil // they alias the frame buffer
	} else {
		d.data = d.data[:0]
	}
	for d.err == nil {
		if !d.f.next() {
			d.err = frameError(d.f.err)
			return false
		}
		switch string(d.f.header(":message-type")) {
		case "event":
			if d.raw {
				d.data, d.event = d.f.payload, d.f.header(":event-type")
				return true
			}
			if string(d.f.header(":event-type")) != "chunk" {
				continue
			}
			if err := d.chunk(d.f.payload); err != nil {
				d.err = &fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "bad chunk payload", Body: bytes.Clone(d.f.payload), Cause: err}
				return false
			}
			return true
		case "exception":
			d.err = exceptionError(string(d.f.header(":exception-type")), d.f.payload)
		case "error":
			code, msg := string(d.f.header(":error-code")), string(d.f.header(":error-message"))
			d.err = &fantasy.Error{Kind: ExceptionKind(code, msg), API: API, Code: code, Message: msg}
		default:
			d.err = &fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "eventstream message without :message-type", Cause: ErrFrame}
		}
	}
	return false
}

// chunk base64-decodes the "bytes" member of {"bytes":"...","p":"..."}
// into d.data; "p" is padding Bedrock adds against length side channels.
func (d *Decoder) chunk(payload []byte) error {
	if src, ok := fastChunk(payload); ok {
		return d.decode64(src)
	}
	d.rd.Reset(payload)
	d.dec.Reset(&d.rd)
	if tok, err := d.dec.ReadToken(); err != nil {
		return err
	} else if tok.Kind() != '{' {
		return ErrFrame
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
			return ErrFrame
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
	if !found {
		return ErrFrame
	}
	return nil
}

func (d *Decoder) decode64(src []byte) error {
	n := base64.StdEncoding.DecodedLen(len(src))
	if cap(d.data) < n {
		d.data = make([]byte, n)
	}
	n, err := base64.StdEncoding.Decode(d.data[:n], src)
	d.data = d.data[:n]
	return err
}

// fastChunk matches the exact shape Bedrock sends,
// {"bytes":"<base64>","p":"<alphanumeric padding>"}, without a JSON
// decoder; anything else takes the general path.
func fastChunk(b []byte) ([]byte, bool) {
	const pre, pad = `{"bytes":"`, `,"p":"`
	if !bytes.HasPrefix(b, []byte(pre)) {
		return nil, false
	}
	b = b[len(pre):]
	i := 0
	for i < len(b) && (alnum(b[i]) || b[i] == '+' || b[i] == '/' || b[i] == '=') {
		i++
	}
	src, rest := b[:i], b[i:]
	if string(rest) == `"}` {
		return src, true
	}
	if len(rest) < 1+len(pad)+2 || rest[0] != '"' || !bytes.HasPrefix(rest[1:], []byte(pad)) || !bytes.HasSuffix(rest, []byte(`"}`)) {
		return nil, false
	}
	for _, c := range rest[1+len(pad) : len(rest)-2] {
		if !alnum(c) {
			return nil, false
		}
	}
	return src, true
}

func alnum(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' }

func frameError(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	if errors.Is(err, ErrPreludeCRC) || errors.Is(err, ErrMessageCRC) || errors.Is(err, ErrFrame) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &fantasy.Error{Kind: fantasy.ErrTransient, API: API, Cause: err}
	}
	return transport.NetError(API, err)
}
