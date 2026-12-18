package chatcompletions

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

// DefaultPath is where requests are POSTed unless Adapter.Prepare says
// otherwise.
const DefaultPath = "/chat/completions"

// Adapter customizes the client for one provider.
type Adapter struct {
	// Prepare edits the wire request w and headers before encoding and
	// returns the path to POST it to; "" means DefaultPath. src is the
	// request w was converted from, for typed options and tool specs.
	Prepare func(ctx context.Context, src *fantasy.Request, w *Request, header http.Header) (path string, err error)
	// Events reads the response body; nil means SSE.
	Events func(body io.Reader) sse.Source
	// Hooks, when set, returns the hooks for one request. It sees the
	// fantasy request, so adapters can read their typed options.
	Hooks func(req *fantasy.Request) Hooks
}

// Hooks extend one request; nil fields do nothing.
type Hooks struct {
	// Part sees each message part once it is converted.
	Part PartFunc
	// Member receives the chunk members this package does not model.
	Member MemberFunc
	// Producer is the Producer of reasoning read from the plain reasoning
	// fields; empty means ProducerOf(API, model).
	Producer string
}

// PartFunc sees part p after conversion: m is the wire message it went
// into and extra the Extra of the element it became (m.Extra for string
// content, else its content part's or tool call's). Reasoning parts come
// last in their message, and returning true for one claims it from the
// default reasoning_content replay.
type PartFunc func(p *fantasy.Part, m *Message, extra *map[string]jsontext.Value) bool

// Client is a fantasy.Model over a chat-completions endpoint. The zero
// Adapter speaks plain OpenAI-compatible SSE.
type Client struct {
	transport.Client
	Adapter Adapter
	// Options apply when a request carries no *Options of its own.
	Options Options
}

var (
	_ fantasy.Model     = (*Client)(nil)
	_ fantasy.Describer = (*Client)(nil)
)

// Describe implements fantasy.Describer.
func (c *Client) Describe() fantasy.Description {
	return fantasy.Description{API: API, BaseURL: c.BaseURL}
}

// Stream sends req and streams the response events.
func (c *Client) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		opts, ok := fantasy.OptionFor[*Options](req)
		if !ok {
			opts = &c.Options
		}
		var h Hooks
		if c.Adapter.Hooks != nil {
			h = c.Adapter.Hooks(req)
		}
		wire, err := newRequest(req, opts, h.Part)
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
			p, err := c.Adapter.Prepare(ctx, req, wire, header)
			if err != nil {
				yield(fantasy.Event{}, prepareError(err))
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
		s.dec.Member = h.Member
		if h.Producer != "" {
			s.producer = h.Producer
		}
		s.tags = newTagSplitter(opts.ReasoningTags)
		// Some servers ignore stream:true and send one JSON reply.
		var src sse.Source
		var reply []byte
		switch {
		case jsonw.IsJSON(resp.Header):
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

func prepareError(err error) error {
	if _, ok := errors.AsType[*fantasy.Error](err); ok {
		return err
	}
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "prepare request", Cause: err}
}
