package messages

import (
	"context"
	"encoding/json/jsontext"
	"iter"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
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
	// Request is the wire request converted from Src. Its Extra is never
	// nil in Prepare, which may add to it.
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
	// Options are the defaults of every request. A request's own *Options
	// are laid over them field by field: a non-zero field replaces the
	// default, Extra merges with the request's keys winning, and a zero
	// field keeps the default.
	// An Extra member of these defaults yields to a field the request's
	// Options sets for the same wire member.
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
		defer resp.Body.Close() //nolint:errcheck // best effort
		src, reply, err := wire.Body(API, resp, c.Adapter.Events, true)
		if err != nil {
			yield(fantasy.Event{}, s.fail(err))
			return
		}
		if src != nil {
			s.run(src, yield)
			return
		}
		r, err := decodeReply(reply, s.capture)
		if err != nil {
			yield(fantasy.Event{}, s.fail(err))
			return
		}
		if fe := replyError(r, reply); fe != nil {
			yield(fantasy.Event{}, s.fail(fe))
			return
		}
		s.replay(r, yield)
	}
}

// send converts, encodes and posts req. The transport returns the pooled
// body buffer once it has stopped reading it.
func (c *Client) send(ctx context.Context, req *fantasy.Request) (*http.Response, error) {
	opts := options(req, &c.Options)
	w, err := newRequest(req, opts)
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
	if len(opts.Betas) > 0 {
		h.Add("Anthropic-Beta", strings.Join(opts.Betas, ","))
	}
	wire.MergeHeader(h, req.Header)
	call := Call{Src: req, Request: w, Header: h, Path: DefaultPath}
	if c.Adapter.Prepare != nil {
		if w.Extra == nil {
			w.Extra = map[string]jsontext.Value{} // for Prepare to add to
		}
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

// decodeReply reads a whole non-streamed reply (wire.DecodeReply). A
// refusal that already names its kind (a content block nested too deeply)
// keeps it. capture is Request.CaptureExtra: it adds ResponseInfo.Extra
// capture to the reply.
func decodeReply(reply []byte, capture bool) (*Response, error) {
	var r Response
	var s []byte
	if err := wire.DecodeReply(API, reply, func(d *jsontext.Decoder) error { return r.decode(d, &s, true, capture) }); err != nil {
		return nil, err
	}
	return &r, nil
}
