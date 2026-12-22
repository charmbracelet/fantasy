package jsonr

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
)

// ErrTrailing reports bytes after the one JSON value a stream payload
// should hold. It is the Cause of a "malformed response" fantasy.Error,
// whose API field names the package.
var ErrTrailing = errors.New("trailing data after the JSON value")

// StreamDecoder decodes a stream's payloads one at a time with no
// per-event setup: the jsontext decoder reads straight from the SSE (or
// eventstream) reader's buffer. Embed it in a package's decoder:
//
//	d.Reset(data)
//	err := e.decode(&d.Decoder, &d.Scratch, d.Capture)
//	if err == nil {
//		err = d.End()
//	}
type StreamDecoder struct {
	// Scratch is the unescaping scratch space the decoder shares.
	Scratch []byte
	// Decoder is the jsontext decoder over the payload Reset last took.
	Decoder jsontext.Decoder
	// Capture is Request.CaptureExtra: it copies unmodeled members into
	// infoExtra for ResponseInfo.Extra; off skips them unread.
	Capture bool

	bb bytes.Buffer
}

// Reset points Decoder at data, which it aliases without copying: every
// string decoded from it must be copied before the next Reset, since
// nothing outlives the source's buffer.
func (d *StreamDecoder) Reset(data []byte) {
	d.bb = *bytes.NewBuffer(data)
	d.Decoder.Reset(&d.bb, jsontext.AllowDuplicateNames(true))
}

// End reports whether the payload was one whole JSON value: whitespace
// after it is fine, anything else is ErrTrailing. Read the next token
// rather than trusting PeekKind, which returns 0 both at EOF and before a
// byte that cannot start a token (x, }, ~, NUL).
func (d *StreamDecoder) End() error {
	if _, err := d.Decoder.ReadToken(); err != io.EOF {
		return ErrTrailing
	}
	return nil
}
