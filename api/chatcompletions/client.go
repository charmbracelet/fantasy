package chatcompletions

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/http"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// DefaultPath is where requests are POSTed unless Adapter.Prepare says
// otherwise.
const DefaultPath = "/chat/completions"

// Adapter customizes the client for one provider.
type Adapter struct {
	// Prepare edits the wire request before it is encoded and returns the
	// path to POST it to; "" means DefaultPath.
	Prepare func(ctx context.Context, req *Request) (path string, err error)
	// Events reads the response body; nil means SSE.
	Events func(body io.Reader) sse.Source
}

// Client is a fantasy.Model over a chat-completions endpoint. The zero
// Adapter speaks plain OpenAI-compatible SSE.
type Client struct {
	transport.Client
	Adapter Adapter
	// Options apply when a request carries no *Options of its own.
	Options Options
}

var _ fantasy.Model = (*Client)(nil)

// Stream sends req and streams the response events.
func (c *Client) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		opts, ok := fantasy.OptionFor[*Options](req)
		if !ok {
			opts = &c.Options
		}
		wire, err := NewRequest(req, opts)
		if err != nil {
			yield(fantasy.Event{}, err)
			return
		}
		wire.Stream = true
		wire.StreamOptions = &StreamOptions{IncludeUsage: true}
		path := DefaultPath
		if c.Adapter.Prepare != nil {
			p, err := c.Adapter.Prepare(ctx, wire)
			if err != nil {
				if _, ok := errors.AsType[*fantasy.Error](err); !ok {
					err = &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "prepare request", Cause: err}
				}
				yield(fantasy.Event{}, err)
				return
			}
			if p != "" {
				path = p
			}
		}
		body, err := Encode(wire)
		if err != nil {
			yield(fantasy.Event{}, &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "encode request", Cause: err})
			return
		}
		header := make(http.Header, len(req.Headers)+1)
		for k, v := range req.Headers {
			header[k] = v
		}
		header.Set("Accept", "text/event-stream")
		resp, err := c.Post(ctx, API, path, body.Bytes(), header)
		if err != nil {
			// The transport may still hold the body after an early error
			// response, so let the GC have this buffer.
			yield(fantasy.Event{}, httpError(err))
			return
		}
		defer func() {
			resp.Body.Close()
			// A server answering 2xx has read the request, so the transport
			// is done with the body bytes.
			body.Release()
		}()
		var src sse.Source
		if c.Adapter.Events != nil {
			src = c.Adapter.Events(resp.Body)
		} else {
			src = sse.NewReader(resp.Body)
		}
		s := newStream(wire.Model, resp.Header, yield)
		s.run(src, func() http.Header { return resp.Trailer })
	}
}
