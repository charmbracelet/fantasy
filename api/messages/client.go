package messages

import (
	"context"
	"encoding/json/v2"
	"io"
	"iter"
	"mime"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

const (
	// DefaultBaseURL is Anthropic's API host.
	DefaultBaseURL = "https://api.anthropic.com"
	// DefaultPath is where requests go unless Adapter.Prepare says otherwise.
	DefaultPath = "/v1/messages"
	// Version is sent as anthropic-version unless Client.Header sets one.
	Version = "2023-06-01"
)

// Adapter retargets the client at a host that speaks this API's payloads
// with a different path, body or framing (Bedrock, Vertex).
type Adapter struct {
	// Prepare edits the wire request and the request headers before the
	// body is encoded, and returns the path to POST to; an empty path means
	// DefaultPath.
	Prepare func(ctx context.Context, req *Request, header http.Header) (path string, err error)
	// Events reads a 2xx response body; nil means SSE, or a single JSON
	// Response when the Content-Type is application/json.
	Events func(body io.Reader) sse.Source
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

var _ fantasy.Model = (*Client)(nil)

// Stream sends req and streams the reply. Nothing happens until the
// returned sequence is ranged over.
func (c *Client) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		resp, release, err := c.send(ctx, req)
		if err != nil {
			yield(fantasy.Event{}, err)
			return
		}
		s := &stream{model: req.Model, header: resp.Header, resp: resp}
		defer func() {
			resp.Body.Close()
			// Only a complete answer proves the server read the request body;
			// on errors and early breaks the buffer is left to the GC.
			if s.done {
				release()
			}
		}()
		switch {
		case c.Adapter.Events != nil:
			s.run(c.Adapter.Events(resp.Body), yield)
		case isJSON(resp.Header):
			var r Response
			if err := json.UnmarshalRead(resp.Body, &r); err != nil {
				yield(fantasy.Event{}, transport.NetError(API, err))
				return
			}
			s.replay(&r, yield)
		default:
			s.run(sse.NewReader(resp.Body), yield)
		}
	}
}

// send converts, encodes and posts req. release returns the body buffer
// to the pool; call it only once the request body is surely consumed. On
// error the buffer is never released: the transport may still be reading it.
func (c *Client) send(ctx context.Context, req *fantasy.Request) (*http.Response, func(), error) {
	w, err := NewRequest(req)
	if err != nil {
		return nil, nil, err
	}
	w.Stream = true
	h := make(http.Header, 2+len(req.Headers))
	if c.Header.Get("Anthropic-Version") == "" {
		h.Set("Anthropic-Version", Version)
	}
	if o, ok := fantasy.OptionFor[*Options](req); ok && len(o.Betas) > 0 {
		h.Set("Anthropic-Beta", strings.Join(o.Betas, ","))
	}
	for k, v := range req.Headers {
		h[http.CanonicalHeaderKey(k)] = v
	}
	path := DefaultPath
	if c.Adapter.Prepare != nil {
		p, err := c.Adapter.Prepare(ctx, w, h)
		if err != nil {
			return nil, nil, err
		}
		if p != "" {
			path = p
		}
	}
	body, release, err := Encode(w)
	if err != nil {
		return nil, nil, &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "encoding request", Cause: err}
	}
	resp, err := c.Post(ctx, API, path, body, h)
	if err != nil {
		return nil, nil, statusError(err)
	}
	return resp, release, nil
}

func isJSON(h http.Header) bool {
	mt, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	return mt == "application/json"
}
