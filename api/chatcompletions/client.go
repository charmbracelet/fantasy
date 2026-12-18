package chatcompletions

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// DefaultPath is where requests are POSTed unless Adapter.Prepare says
// otherwise.
const DefaultPath = "/chat/completions"

// Adapter customizes the client for one provider.
type Adapter struct {
	// Prepare edits the wire request and headers before encoding and returns the
	// path to POST it to; "" means DefaultPath.
	Prepare func(ctx context.Context, req *Request, header http.Header) (path string, err error)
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
		header := make(http.Header, len(req.Headers)+1)
		for k, v := range req.Headers {
			header[k] = v
		}
		header.Set("Accept", "text/event-stream")
		path := DefaultPath
		if c.Adapter.Prepare != nil {
			p, err := c.Adapter.Prepare(ctx, wire, header)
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
		resp, err := c.Post(ctx, API, path, body.Bytes(), header, body.Release)
		if err != nil {
			yield(fantasy.Event{}, httpError(err))
			return
		}
		defer resp.Body.Close()
		s := newStream(wire.Model, resp.Header, yield)
		s.tags = newTagSplitter(opts.ReasoningTags)
		// Some servers ignore stream:true and send one JSON reply.
		var src sse.Source
		var reply []byte
		switch {
		case strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json"):
			if reply, err = io.ReadAll(resp.Body); err != nil {
				yield(fantasy.Event{}, netError(err))
				return
			}
		case c.Adapter.Events != nil:
			src = c.Adapter.Events(resp.Body)
		default:
			src = sse.NewReader(resp.Body)
		}
		s.run(src, reply, func() http.Header { return resp.Trailer })
	}
}
