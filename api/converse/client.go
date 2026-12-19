package converse

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"iter"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// Call is one request on its way out, for Adapter.Prepare.
type Call struct {
	// Src is the caller's request, for typed options; do not modify it.
	Src *fantasy.Request
	// Request is the wire request converted from Src.
	Request *Request
	// Header holds every header to be sent, the client's included, under
	// canonical keys; deleting one keeps it off the wire.
	Header http.Header
	// Path is where the body is POSTed, relative to the base URL; it
	// starts as Path(model, streaming) and must begin with "/": anything
	// else is rejected as ErrInvalidRequest before anything is sent.
	Path string
}

// Adapter supplies what the Converse payloads leave to the host: the
// eventstream framing and AWS error classification (adapters/bedrock).
type Adapter struct {
	// Prepare may edit the Call before the body is encoded. An error that
	// is not a *fantasy.Error is reported as ErrInvalidRequest.
	Prepare func(ctx context.Context, c *Call) error
	// Events reads a converse-stream response: Event is the :event-type
	// header and Data the event JSON. Nil means the client calls the
	// non-streaming /converse endpoint and replays its reply.
	// A nil result fails the request with an ErrUnknown fantasy.Error
	// instead of reading the body as SSE.
	Events func(resp *http.Response) sse.Source
	// Error classifies a non-2xx response. Nil, or a nil result, means
	// {"message"} plus X-Amzn-ErrorType, read here; a *fantasy.Error,
	// wrapped or not and wherever it is in the result, is honoured as
	// returned; any other error, including a typed nil *fantasy.Error,
	// becomes the Cause of that default classification.
	Error func(se *transport.StatusError) error
}

// Client is a fantasy.Model for the Converse API.
type Client struct {
	// Transport posts requests: base URL, auth, HTTP client and headers.
	Transport transport.Client
	Adapter   Adapter
	// Options apply when a request carries no *Options of its own. A request's own Options replace
	// the client's whole, not field by field.
	Options Options
}

var (
	_ fantasy.Model     = (*Client)(nil)
	_ fantasy.Describer = (*Client)(nil)
)

// Describe implements fantasy.Describer.
func (c *Client) Describe() fantasy.Description {
	return fantasy.Description{API: API, BaseURL: c.Transport.BaseURL}
}

// Path is the Converse path for modelID. The id is escaped as one path
// segment, so ARNs keep their ':' and '/' inside it, as the AWS SDKs do.
func Path(modelID string, stream bool) string {
	method := "/converse"
	if stream {
		method = "/converse-stream"
	}
	return "/model/" + escapeSegment(modelID) + method
}

func escapeSegment(s string) string {
	const hex = "0123456789ABCDEF"
	var b []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			if b != nil {
				b = append(b, c)
			}
			continue
		}
		if b == nil {
			b = append(make([]byte, 0, len(s)+8), s[:i]...)
		}
		b = append(b, '%', hex[c>>4], hex[c&15])
	}
	if b == nil {
		return s
	}
	return string(b)
}

// Stream sends req and streams the reply. Nothing happens until the
// returned sequence is ranged over.
func (c *Client) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		resp, err := c.send(ctx, req)
		if err != nil {
			yield(fantasy.Event{}, err)
			return
		}
		defer resp.Body.Close()
		opts := options(req, &c.Options)
		s := &stream{model: req.Model, header: resp.Header, resp: resp, capture: opts.CaptureExtra}
		// A streaming request answered with a plain JSON body is replayed,
		// not framed.
		if c.Adapter.Events != nil && !jsonw.IsJSON(resp.Header) {
			src := c.Adapter.Events(resp)
			if src == nil {
				yield(fantasy.Event{}, s.fail(noEventSource()))
				return
			}
			s.run(src, yield)
			return
		}
		// Bounded like an SSE event, and kept whole so an error body can be
		// handed to Adapter.Error as it would be with a failing status.
		b, err := io.ReadAll(io.LimitReader(resp.Body, sse.DefaultMaxEvent+1))
		if err != nil {
			yield(fantasy.Event{}, s.fail(transport.NetError(API, err)))
			return
		}
		if len(b) > sse.DefaultMaxEvent {
			yield(fantasy.Event{}, s.fail(&fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "reply exceeds the size limit", Cause: sse.ErrTooLarge}))
			return
		}
		r, err := decodeReply(bytes.NewReader(b))
		if err != nil {
			yield(fantasy.Event{}, s.fail(err))
			return
		}
		if isErrorReply(r) {
			// Bedrock's error shape: {"message", "__type"}, with the
			// exception name possibly in a header instead.
			yield(fantasy.Event{}, s.fail(c.httpError(&transport.StatusError{Status: resp.StatusCode, Header: resp.Header, Body: b})))
			return
		}
		s.replay(r, yield)
	}
}

func (c *Client) send(ctx context.Context, req *fantasy.Request) (*http.Response, error) {
	if req.Model == "" {
		return nil, invalid("model", "a Bedrock model id is required")
	}
	w, err := NewRequest(req, &c.Options)
	if err != nil {
		return nil, err
	}
	tc := c.Transport
	h := transport.MergeHeader(make(http.Header, len(tc.Header)+len(req.Header)), tc.Header, req.Header)
	call := Call{Src: req, Request: w, Header: h, Path: Path(w.ModelID, c.Adapter.Events != nil)}
	if c.Adapter.Prepare != nil {
		if err := c.Adapter.Prepare(ctx, &call); err != nil {
			return nil, prepareError(err)
		}
	}
	body, release, err := encode(call.Request, req.EncodeCache)
	if err != nil {
		return nil, &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "encoding request", Cause: err}
	}
	tc.Header = nil // already in h
	resp, err := tc.Post(ctx, API, call.Path, body, call.Header, release)
	if err != nil {
		return nil, c.httpError(err)
	}
	return resp, nil
}

// httpError classifies a failed Post, through Adapter.Error when set.
func (c *Client) httpError(err error) error {
	se, ok := errors.AsType[*transport.StatusError](err)
	if !ok {
		return transport.NetError(API, err)
	}
	if c.Adapter.Error != nil {
		switch e := c.Adapter.Error(se).(type) {
		case nil:
		case *fantasy.Error:
			if e != nil { // a typed nil means the default too
				return e
			}
		default:
			// A wrapped *fantasy.Error is honoured as it is; a typed nil
			// counts as nil, even first in a joined chain, and falls
			// through to the default.
			if w := transport.ErrorWrapper(e); w != nil {
				return w
			}
			fe := statusError(se)
			fe.Cause = e
			return fe
		}
	}
	return statusError(se)
}

// noEventSource is the error for an Adapter.Events that returns nil for a
// response it was given; reading the body as SSE would only misreport it.
func noEventSource() error {
	return &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "adapter returned no event source"}
}

// prepareError reports a failed Adapter.Prepare.
func prepareError(err error) error {
	if _, ok := errors.AsType[*fantasy.Error](err); ok {
		return err
	}
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "prepare request", Cause: err}
}

// statusError reads Bedrock's error shape without the bedrock adapter.
func statusError(se *transport.StatusError) *fantasy.Error {
	code, _, _ := strings.Cut(se.Header.Get("X-Amzn-Errortype"), ":")
	return se.Classify(API, code, parseMessage(se.Body))
}

func decodeReply(body io.Reader) (*Response, error) {
	h := &jsonw.Head{R: body}
	d := jsontext.NewDecoder(h, jsontext.AllowDuplicateNames(true))
	var r Response
	if err := r.UnmarshalJSONFrom(d); err != nil {
		return nil, h.Error(API, err)
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed response", Cause: errTrailing}
	}
	return &r, nil
}

// isErrorReply reports a body that is an error, not a message: it has no
// output and no stop reason, only the "message" (or "Message") member
// Bedrock's errors carry.
func isErrorReply(r *Response) bool {
	if len(r.Output.Message.Content) > 0 || r.StopReason != "" {
		return false
	}
	_, a := r.Extra["message"]
	_, b := r.Extra["Message"]
	return a || b
}
