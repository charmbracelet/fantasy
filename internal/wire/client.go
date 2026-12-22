// Package wire is the client half shared by the api packages: reading a
// reply (framing, bounds, error bodies), finishing a stream, and the
// conversion policies every API spells the same way. The encoder kit is
// internal/jsonw, the decoder kit internal/jsonr.
package wire

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// MaxReply bounds a whole non-streamed 200 reply, as sse.DefaultMaxEvent
// bounds one event: a server that answers a streaming request with an
// endless JSON body is rejected, not buffered without limit.
const MaxReply = 32 << 20

// HTTPError classifies a failed Post. A network failure is a NetError; a
// non-2xx status goes to custom (Adapter.Error) first, whose *fantasy.Error
// is honoured as returned, wrapped or not and wherever it is in the
// result. A nil custom, a nil result, or a typed nil *fantasy.Error means
// classify, the API's own reading of the status and body; any other error
// from custom becomes its Cause.
func HTTPError(api string, custom func(*transport.StatusError) error, classify func(*transport.StatusError) *fantasy.Error, err error) error {
	se, ok := errors.AsType[*transport.StatusError](err)
	if !ok {
		return transport.NetError(api, err)
	}
	if custom != nil {
		switch e := custom(se).(type) {
		case nil:
		case *fantasy.Error:
			if e != nil { // a typed nil means the default too
				return e
			}
		default:
			// A wrapped *fantasy.Error is honoured as it is; a typed nil
			// counts as nil, even first in a joined chain, and falls
			// through to the default.
			if w := errorWrapper(e); w != nil {
				return w
			}
			fe := classify(se)
			fe.Cause = e
			return fe
		}
	}
	return classify(se)
}

// errorWrapper returns the error in err's tree that carries the first
// non-nil *fantasy.Error, or nil when there is none: err itself when
// errors.AsType finds a non-nil one in it. errors.AsType stops at the first
// *fantasy.Error even when it is a typed nil, which hides a real one behind
// it, as in errors.Join((*fantasy.Error)(nil), quota); then the part of the
// tree that wraps the real one is returned instead, so HTTPError keeps the
// adapter's classification. A typed nil alone is no error: a caller reading Kind or Cause from the result of errors.AsType
// would dereference a nil pointer.
func errorWrapper(err error) error {
	if err == nil {
		return nil
	}
	if fe, ok := err.(*fantasy.Error); ok {
		if fe != nil {
			return err
		}
		return nil
	}
	if fe, ok := errors.AsType[*fantasy.Error](err); ok && fe != nil {
		return err
	}
	// The first *fantasy.Error in err is a typed nil: look past it.
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		for _, c := range e.Unwrap() {
			if w := errorWrapper(c); w != nil {
				return w
			}
		}
	case interface{ Unwrap() error }:
		return errorWrapper(e.Unwrap())
	}
	return nil
}

// PrepareError reports a failed Adapter.Prepare: an error that is already
// a *fantasy.Error stands, anything else is the caller's request being
// impossible to express.
func PrepareError(api string, err error) error {
	if _, ok := errors.AsType[*fantasy.Error](err); ok {
		return err
	}
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api, Message: "prepare request", Cause: err}
}

// NoEventSource is the error for an Adapter.Events that returns nil for a
// response it was given; reading the body as SSE would only misreport it.
func NoEventSource(api string) error {
	return &fantasy.Error{Kind: fantasy.ErrUnknown, API: api, Message: "adapter returned no event source"}
}

// Body reads a 200 reply: as an event source when it is framed as one, or
// as one whole JSON body otherwise. Exactly one of src and reply is
// non-nil when err is nil.
//
// events, when non-nil, is the adapter's own framing (AWS eventstream, a
// provider's variant), Adapter.Events: it reads resp.Body itself, so the
// body is never sniffed ahead of it. A nil result is NoEventSource. With
// events nil and sniff set, an untrustworthy Content-Type is decided by the
// body's first bytes (Framing), so SSE served as text/plain is a stream, and
// a gateway's HTML page, or JSON served as text/event-stream, a reply; with
// sniff unset every reply is read whole, as the non-streaming Converse
// endpoint needs.
func Body(api string, resp *http.Response, events func(*http.Response) sse.Source, sniff bool) (src sse.Source, reply []byte, err error) {
	rbody, stream := Framing(resp.Header, resp.Body, sniff && events == nil)
	switch {
	case events != nil && !IsJSON(resp.Header):
		if src = events(resp); src == nil {
			return nil, nil, NoEventSource(api)
		}
		return src, nil, nil
	case events == nil && stream && sniff:
		r := sse.NewReader(rbody)
		r.Comments = true // keepalives
		return r, nil, nil
	default:
		reply, err = DecodeWhole(api, rbody)
		return nil, reply, err
	}
}

// DecodeReply decodes b, a whole reply Body returned, with decode, which
// reads the one value it holds. An error that is already a *fantasy.Error
// stands. A body with no value is Empty and one that ends early a network
// error, as it usually is one; anything else is the server sending
// something other than the expected JSON, which NotJSON quotes. Data after
// the value makes the reply malformed.
func DecodeReply(api string, b []byte, decode func(*jsontext.Decoder) error) error {
	d := jsontext.NewDecoder(bytes.NewReader(b), jsontext.AllowDuplicateNames(true))
	if err := decode(d); err != nil {
		if fe, ok := err.(*fantasy.Error); ok {
			return fe
		}
		if errors.Is(err, io.EOF) { // no value at all
			return Empty(api)
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return transport.NetError(api, err)
		}
		fe := NotJSON(api, Snippet(b))
		fe.Cause = err
		return fe
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return &fantasy.Error{Kind: fantasy.ErrUnknown, API: api, Message: "malformed response", Cause: jsonr.ErrTrailing}
	}
	return nil
}

// DecodeWhole reads the whole body of a non-streamed reply for decoding,
// bounded by MaxReply. A read failure is a network error, a body with
// nothing in it is Empty, and an oversized one is ErrTransient wrapping
// sse.ErrTooLarge: the server answered, but not with anything a client
// can hold.
func DecodeWhole(api string, body io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(body, MaxReply+1))
	if err != nil {
		return nil, transport.NetError(api, err)
	}
	if len(b) > MaxReply {
		return nil, &fantasy.Error{Kind: fantasy.ErrTransient, API: api, Message: "reply exceeds the size limit", Cause: sse.ErrTooLarge}
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, Empty(api)
	}
	return b, nil
}
