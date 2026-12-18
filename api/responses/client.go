package responses

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"iter"
	"net/http"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

const (
	// DefaultBaseURL is OpenAI's API host.
	DefaultBaseURL = "https://api.openai.com/v1"
	// DefaultPath is where requests go unless Adapter.Prepare says otherwise.
	DefaultPath = "/responses"
)

// Adapter retargets the client at a host that speaks this API's payloads
// with a different path, body, framing or errors.
type Adapter struct {
	// Prepare edits the wire request w and headers before the body is
	// encoded, and returns the path to POST to; "" means DefaultPath. src is
	// the request w was converted from, for typed options.
	Prepare func(ctx context.Context, src *fantasy.Request, w *Request, header http.Header) (path string, err error)
	// Events reads a 2xx streaming body; nil means SSE. A 2xx body with
	// Content-Type application/json is always one Response.
	Events func(body io.Reader) sse.Source
	// Error classifies a non-2xx response; nil means ClassifyStatus.
	Error func(*transport.StatusError) *fantasy.Error
}

// Client is a fantasy.Model for the Responses API.
type Client struct {
	transport.Client
	Adapter Adapter
	// Options apply when a request carries no *Options of its own.
	Options Options
}

// New returns a client for api.openai.com authorized with apiKey.
func New(apiKey string) *Client {
	return &Client{Client: transport.Client{BaseURL: DefaultBaseURL, Auth: transport.Bearer(apiKey)}}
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
		defer resp.Body.Close()
		s := &stream{model: req.Model, header: resp.Header, resp: resp}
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
	opts, ok := fantasy.OptionFor[*Options](req)
	if !ok {
		opts = &c.Options
	}
	w, err := NewRequest(req, opts)
	if err != nil {
		return nil, err
	}
	w.Stream = true
	// Prepare sees the full header set so an adapter can move or drop any.
	h := make(http.Header, 1+len(c.Header)+len(req.Headers))
	for k, v := range c.Header {
		h[http.CanonicalHeaderKey(k)] = v
	}
	for k, v := range req.Headers {
		h[http.CanonicalHeaderKey(k)] = v
	}
	h.Set("Accept", "text/event-stream")
	path := DefaultPath
	if c.Adapter.Prepare != nil {
		p, err := c.Adapter.Prepare(ctx, req, w, h)
		if err != nil {
			if _, ok := errors.AsType[*fantasy.Error](err); !ok {
				err = &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "prepare request", Cause: err}
			}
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
	tc.Header = nil // already in h; don't re-add what Prepare removed
	resp, err := tc.Post(ctx, API, path, body, h, release)
	if err != nil {
		if se, ok := errors.AsType[*transport.StatusError](err); ok && c.Adapter.Error != nil {
			return nil, c.Adapter.Error(se)
		}
		return nil, statusError(err)
	}
	return resp, nil
}

// decodeReply reads a whole non-streamed reply; a truncated body is
// reported as a network error, as it usually is one.
func decodeReply(body io.Reader) (*Response, error) {
	d := jsontext.NewDecoder(body, jsontext.AllowDuplicateNames(true))
	var r Response
	if err := r.UnmarshalJSONFrom(d); err != nil {
		return nil, transport.NetError(API, err)
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed response", Cause: errTrailing}
	}
	return &r, nil
}
