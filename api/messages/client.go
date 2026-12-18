package messages

import (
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

const (
	// DefaultBaseURL is Anthropic's API host.
	DefaultBaseURL = "https://api.anthropic.com"
	// DefaultPath is where requests go unless Adapter.Prepare says otherwise.
	DefaultPath = "/v1/messages"
	// Version is sent as anthropic-version unless a header overrides it.
	Version = "2023-06-01"
)

// Adapter retargets the client at a host that speaks this API's payloads
// with a different path, body or framing (Bedrock, Vertex).
type Adapter struct {
	// Prepare edits the wire request w and the request headers before the
	// body is encoded, and returns the path to POST to; an empty path means
	// DefaultPath. src is the request w was converted from, for typed
	// options.
	Prepare func(ctx context.Context, src *fantasy.Request, w *Request, header http.Header) (path string, err error)
	// Events reads a 2xx streaming body; nil means SSE. A 2xx body with
	// Content-Type application/json is always one Response.
	Events func(body io.Reader) sse.Source
	// Error classifies a non-2xx response; nil, or a nil result, means
	// Anthropic's error body.
	Error func(*transport.StatusError) *fantasy.Error
}

// Client is a fantasy.Model for the Messages API.
type Client struct {
	transport.Client
	Adapter Adapter
}

// New returns a client for api.anthropic.com authorized with apiKey.
func New(apiKey string) *Client {
	return &Client{Client: transport.Client{BaseURL: DefaultBaseURL, Auth: transport.Header("x-api-key", apiKey)}}
}

var (
	_ fantasy.Model     = (*Client)(nil)
	_ fantasy.Describer = (*Client)(nil)
)

// Describe implements fantasy.Describer.
func (c *Client) Describe() fantasy.Description {
	return fantasy.Description{API: API, BaseURL: c.BaseURL}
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
		s := &stream{model: req.Model, header: resp.Header, resp: resp}
		defer resp.Body.Close()
		switch {
		case jsonw.IsJSON(resp.Header):
			r, err := decodeReply(resp.Body)
			if err != nil {
				yield(fantasy.Event{}, err)
				return
			}
			s.replay(r, yield)
		case c.Adapter.Events != nil:
			s.run(c.Adapter.Events(resp.Body), yield)
		default:
			s.run(sse.NewReader(resp.Body), yield)
		}
	}
}

// send converts, encodes and posts req. The transport returns the pooled
// body buffer once it has stopped reading it.
func (c *Client) send(ctx context.Context, req *fantasy.Request) (*http.Response, error) {
	w, err := NewRequest(req)
	if err != nil {
		return nil, err
	}
	w.Stream = true
	// Prepare sees the full header set, client-wide ones included, so an
	// adapter can move or drop any of them.
	h := make(http.Header, 2+len(c.Header)+len(req.Headers))
	h.Set("Anthropic-Version", Version)
	for k, v := range c.Header {
		h[http.CanonicalHeaderKey(k)] = v
	}
	if o, ok := fantasy.OptionFor[*Options](req); ok && len(o.Betas) > 0 {
		h.Add("Anthropic-Beta", strings.Join(o.Betas, ","))
	}
	for k, v := range req.Headers {
		h[http.CanonicalHeaderKey(k)] = v
	}
	path := DefaultPath
	if c.Adapter.Prepare != nil {
		p, err := c.Adapter.Prepare(ctx, req, w, h)
		if err != nil {
			return nil, err
		}
		if p != "" {
			path = p
		}
	}
	body, release, err := Encode(w)
	if err != nil {
		return nil, &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "encoding request", Cause: err}
	}
	tc := c.Client
	tc.Header = nil // already in h; don't let the transport re-add what Prepare removed
	resp, err := tc.Post(ctx, API, path, body, h, release)
	if err != nil {
		if se, ok := errors.AsType[*transport.StatusError](err); ok && c.Adapter.Error != nil {
			if fe := c.Adapter.Error(se); fe != nil {
				return nil, fe
			}
		}
		return nil, statusError(err)
	}
	return resp, nil
}

// decodeReply reads a whole non-streamed reply. Anything after the one
// value is a malformed response; failures inside it are reported as
// network errors, as a truncated body usually is.
func decodeReply(body io.Reader) (*Response, error) {
	d := jsontext.NewDecoder(body)
	var r Response
	if err := r.UnmarshalJSONFrom(d); err != nil {
		return nil, transport.NetError(API, err)
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed response", Cause: errTrailing}
	}
	return &r, nil
}
