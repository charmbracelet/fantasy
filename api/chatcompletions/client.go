package chatcompletions

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"iter"
	"net/http"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// DefaultPath is where requests are POSTed unless Adapter.Prepare says
// otherwise.
const DefaultPath = "/chat/completions"

// Call is one request on its way out, for Adapter.Prepare to edit.
type Call struct {
	// Src is the request being sent, for typed options and tool specs. It
	// must not be modified.
	Src *fantasy.Request
	// Request is the wire request converted from Src, before encoding. Its
	// Extra is never nil in Prepare, which may add to it.
	Request *Request
	// Header holds every header the request will carry except
	// Content-Type and what Transport.Auth adds: Accept, then
	// Transport.Header, then Src.Header, each replacing the one before per
	// key, with canonical keys. Prepare may set or delete any of them.
	Header http.Header
	// Path is where the body is POSTed, relative to the base URL. It starts
	// as DefaultPath and must begin with "/"; anything else is rejected
	// as ErrInvalidRequest before anything is sent.
	Path string
}

// Adapter customizes the client for one provider. The zero Adapter speaks
// plain OpenAI-compatible SSE.
type Adapter struct {
	// Name is the provider's name ("openrouter", "bedrock"), which
	// Describe reports as Description.Provider. It changes nothing sent.
	Name string
	// Prepare edits the call before the body is encoded. An error that is
	// not a *fantasy.Error is wrapped in one of Kind ErrInvalidRequest.
	Prepare func(ctx context.Context, c *Call) error
	// Events reads a 2xx streaming response; nil means SSE. A body with
	// Content-Type application/json is always read as one reply instead.
	// Returning nil from a non-nil Events fails the request with an
	// ErrUnknown fantasy.Error rather than reading the body as SSE.
	Events func(*http.Response) sse.Source
	// Error classifies a non-2xx response. When it is nil or returns nil
	// the package's own classification applies; a *fantasy.Error, wrapped
	// or not and wherever it is in the result, is honoured as returned;
	// any other error, including a typed nil *fantasy.Error, becomes the
	// Cause of the default classification.
	Error func(*transport.StatusError) error
	// Hooks, when set, returns the conversion and decoding hooks for one
	// request. It sees the fantasy request, so adapters can read their
	// typed options.
	Hooks func(req *fantasy.Request) Hooks
}

// Hooks reach into one request's conversion and stream decoding, where
// Prepare cannot: Part runs while Src is converted, before Prepare;
// Member and Producer while the response streams. Nil fields do nothing.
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
// content, else its content part's or tool call's). p is a copy, valid
// only during the call: edit m or *extra to change the wire request, as
// edits to p reach neither the request nor the caller's history. Values p
// points to (Reasoning, ToolCall, ToolResult, File, Cache, Provider) are
// shared with the history and must not be edited. Reasoning parts come
// last in their message, and returning true for one claims it from the
// default reasoning_content replay.
type PartFunc func(p *fantasy.Part, m *Message, extra *map[string]jsontext.Value) bool

// Client is a fantasy.Model over a chat-completions endpoint.
type Client struct {
	// Transport posts the requests; its BaseURL ends before DefaultPath,
	// e.g. "https://api.openai.com/v1".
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

// New returns a client for the server at baseURL (up to, not including,
// DefaultPath) authorized with "Authorization: Bearer apiKey". An empty
// apiKey sends no Authorization header, for local servers.
func New(baseURL, apiKey string) *Client {
	return &Client{Transport: transport.Client{BaseURL: baseURL, Auth: transport.Bearer(apiKey)}}
}

var (
	_ fantasy.Model     = (*Client)(nil)
	_ fantasy.Describer = (*Client)(nil)
)

// Describe implements fantasy.Describer.
func (c *Client) Describe() fantasy.Description {
	return fantasy.Description{Provider: c.Adapter.Name, API: API, BaseURL: c.Transport.BaseURL}
}

// Stream sends req and streams the response events. Nothing happens until
// the returned sequence is ranged over.
func (c *Client) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		opts := options(req, &c.Options)
		var h Hooks
		if c.Adapter.Hooks != nil {
			h = c.Adapter.Hooks(req)
		}
		w, err := newRequest(req, opts, h.Part)
		if err != nil {
			yield(fantasy.Event{}, err)
			return
		}
		w.Stream = true
		w.StreamOptions = &StreamOptions{IncludeUsage: true}
		call := Call{Src: req, Request: w, Header: c.header(req), Path: DefaultPath}
		if c.Adapter.Prepare != nil {
			if w.Extra == nil {
				w.Extra = map[string]jsontext.Value{} // for Prepare to add to
			}
			if err := c.Adapter.Prepare(ctx, &call); err != nil {
				yield(fantasy.Event{}, wire.PrepareError(API, err))
				return
			}
		}
		body, err := encode(call.Request, req.EncodeCache)
		if err != nil {
			yield(fantasy.Event{}, &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Message: "encoding request", Cause: err})
			return
		}
		resp, err := c.Transport.Post(ctx, API, call.Path, body.Bytes(), call.Header, body.Release)
		if err != nil {
			yield(fantasy.Event{}, c.httpError(err))
			return
		}
		defer resp.Body.Close() //nolint:errcheck // best effort
		s := newStream(req.Model, resp.Header, yield, req.CaptureExtra)
		s.dec.Member = h.Member
		if h.Producer != "" {
			s.producer = h.Producer
		}
		s.tags = newTagSplitter(opts.ReasoningTags)
		// Some servers ignore stream:true and send one JSON reply.
		src, reply, err := wire.Body(API, resp, c.Adapter.Events, true)
		if err != nil {
			s.fail(err)
			return
		}
		if reply != nil {
			// run skips anything that is not an object, as it does for
			// stream keepalives; for a whole reply that would swallow an
			// HTML page, so name it here. An empty reply is already an error.
			if t := bytes.TrimSpace(reply); t[0] != '{' {
				if _, ok := parseErrorBody(t); ok { // Gemini's [{"error":{...}}]
					s.fail(streamError(t))
					return
				}
				s.fail(wire.NotJSON(API, wire.Snippet(reply)))
				return
			}
		}
		s.run(src, reply, func() http.Header { return wire.DrainTrailer(resp) })
	}
}

// header builds Call.Header. Accept goes first so a caller's own wins.
func (c *Client) header(req *fantasy.Request) http.Header {
	h := make(http.Header, 1+len(c.Transport.Header)+len(req.Header))
	h.Set("Accept", "text/event-stream")
	return wire.MergeHeader(h, c.Transport.Header, req.Header)
}

// httpError classifies a failed Post, through Adapter.Error when set.
func (c *Client) httpError(err error) error {
	return wire.HTTPError(API, c.Adapter.Error, statusError, err)
}
