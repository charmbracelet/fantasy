package messages

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"io"
	"iter"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

const (
	// DefaultBaseURL is Anthropic's API host.
	DefaultBaseURL = "https://api.anthropic.com"
	// DefaultPath is where requests go unless Adapter.Prepare says otherwise.
	DefaultPath = "/v1/messages"
	// Version is sent as anthropic-version unless a header overrides it.
	Version = "2023-06-01"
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
	// starts as DefaultPath and must begin with "/": anything else is
	// rejected as ErrInvalidRequest before anything is sent.
	Path string
}

// Adapter retargets the client at a host that speaks this API's payloads
// with a different path, body, framing or errors (Bedrock, Vertex).
type Adapter struct {
	// Name is the provider's name ("openrouter", "bedrock"), which
	// Describe reports as Description.Provider. It changes nothing sent.
	Name string
	// Prepare may edit the Call before the body is encoded. An error that
	// is not a *fantasy.Error is reported as ErrInvalidRequest.
	Prepare func(ctx context.Context, c *Call) error
	// Events reads a 2xx streaming response; nil means SSE. A 2xx body
	// with Content-Type application/json is always one Response.
	// A nil result fails the request with an ErrUnknown fantasy.Error
	// instead of reading the body as SSE.
	Events func(resp *http.Response) sse.Source
	// Error classifies a non-2xx response. Nil, or a nil result, means
	// Anthropic's error body; a *fantasy.Error, wrapped or not and
	// wherever it is in the result, is honoured as returned; any other
	// error, including a typed nil *fantasy.Error, becomes the Cause of that
	// default classification.
	Error func(se *transport.StatusError) error
}

// Client is a fantasy.Model for the Messages API.
type Client struct {
	// Transport posts requests: base URL, auth, HTTP client and headers.
	Transport transport.Client
	Adapter   Adapter
	// Options apply when a request carries no *Options of its own. A request's own Options replace
	// the client's whole, not field by field.
	Options Options
}

// New returns a client for api.anthropic.com authorized with apiKey. An
// empty apiKey sends no x-api-key header.
func New(apiKey string) *Client {
	return &Client{Transport: transport.Client{BaseURL: DefaultBaseURL, Auth: transport.Header("x-api-key", apiKey)}}
}

var (
	_ fantasy.Model     = (*Client)(nil)
	_ fantasy.Describer = (*Client)(nil)
)

// Describe implements fantasy.Describer.
func (c *Client) Describe() fantasy.Description {
	return fantasy.Description{Provider: c.Adapter.Name, API: API, BaseURL: c.Transport.BaseURL}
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
		s := &stream{model: req.Model, header: resp.Header, resp: resp, capture: req.CaptureExtra}
		defer resp.Body.Close()
		// Only an event stream, or a body that opens like one (wire.Framing),
		// is read as SSE; any other is one JSON reply, so a text/plain or
		// text/html answer is quoted, not misread as an empty stream.
		var events func(io.Reader) sse.Source
		if c.Adapter.Events != nil {
			// The adapter reads resp.Body itself; wire.Framing never peeks
			// when an adapter supplies the event source.
			events = func(io.Reader) sse.Source { return c.Adapter.Events(resp) }
		}
		src, reply, err := wire.Body(API, resp, events, c.Adapter.Events == nil)
		if err != nil {
			yield(fantasy.Event{}, s.fail(err))
			return
		}
		if src != nil {
			s.run(src, yield)
			return
		}
		r, err := decodeReply(bytes.NewReader(reply), s.capture)
		if err != nil {
			yield(fantasy.Event{}, s.fail(err))
			return
		}
		s.replay(r, yield)
	}
}

// send converts, encodes and posts req. The transport returns the pooled
// body buffer once it has stopped reading it.
func (c *Client) send(ctx context.Context, req *fantasy.Request) (*http.Response, error) {
	w, err := NewRequest(req, &c.Options)
	if err != nil {
		return nil, err
	}
	w.Stream = true
	// Prepare sees the full header set, client-wide ones included, so an
	// adapter can move or drop any of them.
	tc := c.Transport
	h := make(http.Header, 2+len(tc.Header)+len(req.Header))
	h.Set("Anthropic-Version", Version)
	wire.MergeHeader(h, tc.Header)
	if o := options(req, &c.Options); len(o.Betas) > 0 {
		h.Add("Anthropic-Beta", strings.Join(o.Betas, ","))
	}
	wire.MergeHeader(h, req.Header)
	call := Call{Src: req, Request: w, Header: h, Path: DefaultPath}
	if c.Adapter.Prepare != nil {
		if err := c.Adapter.Prepare(ctx, &call); err != nil {
			return nil, wire.PrepareError(API, err)
		}
	}
	body, release, err := encode(call.Request, req.EncodeCache)
	if err != nil {
		return nil, &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "encoding request", Cause: err}
	}
	resp, err := c.Transport.Post(ctx, API, call.Path, body, call.Header, release)
	if err != nil {
		return nil, c.httpError(err)
	}
	return resp, nil
}

// httpError classifies a failed Post, through Adapter.Error when set.
func (c *Client) httpError(err error) error {
	return wire.HTTPError(API, c.Adapter.Error, statusError, err)
}

// decodeReply reads a whole non-streamed reply. Anything after the one
// value is a malformed response; failures inside it are reported as
// network errors, as a truncated body usually is. capture is
// Request.CaptureExtra: it adds ResponseInfo.Extra capture to the reply.
func decodeReply(body io.Reader, capture bool) (*Response, error) {
	h := &wire.Head{R: body}
	d := jsontext.NewDecoder(h, jsontext.AllowDuplicateNames(true))
	var r Response
	var s []byte
	if err := r.decode(d, &s, true, capture); err != nil {
		// A refusal that already names its kind (a content block nested too
		// deeply) keeps it instead of becoming a malformed reply.
		if fe, ok := err.(*fantasy.Error); ok {
			return nil, fe
		}
		return nil, h.Error(API, err)
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed response", Cause: jsonr.ErrTrailing}
	}
	return &r, nil
}
