// Package eventstream frames application/vnd.amazon.eventstream messages,
// the binary framing of AWS streaming replies: Reader for the bedrock
// adapter's client side, Append and Writer for a server answering in it.
package eventstream

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
)

const (
	preludeLen = 12 // total length, headers length, prelude CRC
	minMessage = preludeLen + 4
	// MaxMessage bounds one message; Bedrock's are a few KiB.
	MaxMessage = 16 << 20
)

// The errors of a stream that is not well framed.
var (
	ErrPreludeCRC = errors.New("eventstream: prelude checksum mismatch")
	ErrMessageCRC = errors.New("eventstream: message checksum mismatch")
	ErrFrame      = errors.New("eventstream: malformed frame")
)

// Header value types from the eventstream spec.
const (
	TypeTrue = iota
	TypeFalse
	TypeByte
	TypeInt16
	TypeInt32
	TypeInt64
	TypeBytes
	TypeString
	TypeTimestamp
	TypeUUID
)

// Header is one header of a message.
type Header struct {
	Name  []byte
	Type  byte
	Value []byte // raw value; length prefix stripped for bytes and strings
}

// Reader reads messages from R, reusing one buffer: Headers and Payload are
// the current message's, valid until the next call to Next.
type Reader struct {
	R       io.Reader
	Headers []Header
	Payload []byte
	// Err is what stopped Next: io.EOF at a clean end of the stream.
	Err error
	buf []byte
}

// Next reads the next message, reporting whether there was a valid one.
func (f *Reader) Next() bool {
	if f.Err != nil {
		return false
	}
	if cap(f.buf) < preludeLen {
		f.buf = make([]byte, 4<<10)
	}
	b := f.buf[:preludeLen]
	if _, err := io.ReadFull(f.R, b); err != nil {
		f.Err = err
		return false
	}
	total := binary.BigEndian.Uint32(b)
	hlen := binary.BigEndian.Uint32(b[4:])
	pcrc := crc32.ChecksumIEEE(b[:8])
	if pcrc != binary.BigEndian.Uint32(b[8:]) {
		f.Err = ErrPreludeCRC
		return false
	}
	if total < minMessage || total > MaxMessage || hlen > total-minMessage {
		f.Err = ErrFrame
		return false
	}
	if uint32(cap(f.buf)) < total {
		nb := make([]byte, total)
		copy(nb, b)
		f.buf = nb
	}
	b = f.buf[:total]
	if _, err := io.ReadFull(f.R, b[preludeLen:]); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		f.Err = err
		return false
	}
	// The message CRC covers the prelude too; continue from its CRC.
	if crc32.Update(pcrc, crc32.IEEETable, b[8:total-4]) != binary.BigEndian.Uint32(b[total-4:]) {
		f.Err = ErrMessageCRC
		return false
	}
	end := preludeLen + hlen
	f.Headers, f.Err = parseHeaders(f.Headers[:0], b[preludeLen:end])
	f.Payload = b[end : total-4]
	return f.Err == nil
}

// Header returns the value of the named header, or nil.
func (f *Reader) Header(name string) []byte {
	for i := range f.Headers {
		if string(f.Headers[i].Name) == name {
			return f.Headers[i].Value
		}
	}
	return nil
}

func parseHeaders(dst []Header, b []byte) ([]Header, error) {
	for len(b) > 0 {
		n := int(b[0])
		if len(b) < 2+n {
			return dst, ErrFrame
		}
		h := Header{Name: b[1 : 1+n], Type: b[1+n]}
		b = b[2+n:]
		var size int
		switch h.Type {
		case TypeTrue, TypeFalse:
		case TypeByte:
			size = 1
		case TypeInt16:
			size = 2
		case TypeInt32:
			size = 4
		case TypeInt64, TypeTimestamp:
			size = 8
		case TypeUUID:
			size = 16
		case TypeBytes, TypeString:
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
		h.Value = b[:size]
		if h.Type == TypeBytes || h.Type == TypeString {
			h.Value = h.Value[2:]
		}
		dst = append(dst, h)
		b = b[size:]
	}
	return dst, nil
}
