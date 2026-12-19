package generatecontent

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

// DefaultBaseURL is the Gemini API (AI Studio) host and version.
const DefaultBaseURL = "https://generativelanguage.googleapis.com/v1beta"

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
	// starts as Path(model) and must begin with "/": anything else is
	// rejected as ErrInvalidRequest before anything is sent.
	Path string
}

// Adapter retargets the client at a host that speaks this API's payloads
// with a different path, body, auth or errors (Vertex AI).
type Adapter struct {
	// Prepare may edit the Call before the body is encoded. An error that
	// is not a *fantasy.Error is reported as ErrInvalidRequest.
	Prepare func(ctx context.Context, c *Call) error
	// Events reads a 2xx streaming response; nil means SSE. A 2xx body
	// with Content-Type application/json is always one Response or an
	// array of them.
	// A nil result fails the request with an ErrUnknown fantasy.Error
	// instead of reading the body as SSE.
	Events func(resp *http.Response) sse.Source
	// Error classifies a non-2xx response. Nil, or a nil result, means
	// the google.rpc.Status body; a *fantasy.Error, wrapped or not and
	// wherever it is in the result, is honoured as returned; any other
	// error, including a typed nil *fantasy.Error, becomes the Cause of that
	// default classification.
	Error func(se *transport.StatusError) error
}

// Client is a fantasy.Model for the generateContent API.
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

// New returns a client for the Gemini API authorized with apiKey. An
// empty apiKey sends no x-goog-api-key header.
func New(apiKey string) *Client {
	c := &Client{Transport: transport.Client{BaseURL: DefaultBaseURL}}
	if apiKey != "" {
		c.Transport.Auth = transport.Header("x-goog-api-key", apiKey)
	}
	return c
}

// Path is the streaming path for model. A bare id goes under models/; a
// resource name (tunedModels/x, models/x) is used as given.
func Path(model string) string {
	if !strings.Contains(model, "/") {
		model = "models/" + model
	}
	return "/" + model + ":streamGenerateContent?alt=sse"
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
		s := newStream(req.Model, resp, opts.CaptureExtra)
		// Only an event stream, or a body that opens like one (jsonw.Framing),
		// is read as SSE; any other is one JSON reply, so a text/plain or
		// text/html answer is quoted, not misread as an empty stream.
		rbody, stream := jsonw.Framing(resp.Header, resp.Body, c.Adapter.Events == nil)
		switch {
		case jsonw.IsJSON(resp.Header) || !stream && c.Adapter.Events == nil:
			rs, err := decodeReplies(rbody, s.capture)
			if err != nil {
				yield(fantasy.Event{}, s.fail(err))
				return
			}
			s.replay(rs, yield)
		case c.Adapter.Events != nil:
			src := c.Adapter.Events(resp)
			if src == nil {
				yield(fantasy.Event{}, s.fail(noEventSource()))
				return
			}
			s.run(src, yield)
		default:
			src := sse.NewReader(rbody)
			src.Comments = true
			s.run(src, yield)
		}
	}
}

func (c *Client) send(ctx context.Context, req *fantasy.Request) (*http.Response, error) {
	if req.Model == "" {
		return nil, invalid("model", "a model is required")
	}
	w, err := NewRequest(req, &c.Options)
	if err != nil {
		return nil, err
	}
	tc := c.Transport
	h := transport.MergeHeader(make(http.Header, len(tc.Header)+len(req.Header)), tc.Header, req.Header)
	call := Call{Src: req, Request: w, Header: h, Path: Path(w.Model)}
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

// decodeReplies reads a JSON body: one Response, or an array of them.
// capture is Options.CaptureExtra: it adds ResponseInfo.Extra capture to
// each reply.
func decodeReplies(body io.Reader, capture bool) ([]Response, error) {
	h := &jsonw.Head{R: body}
	d := jsontext.NewDecoder(h, jsontext.AllowDuplicateNames(true))
	var rs []Response
	var err error
	if d.PeekKind() == '[' {
		err = array(d, func() error {
			var r Response
			var s []byte
			err := r.decode(d, &s, true, capture)
			rs = append(rs, r)
			return err
		})
	} else {
		var r Response
		var s []byte
		err = r.decode(d, &s, true, capture)
		rs = append(rs, r)
	}
	if err != nil {
		return nil, h.Error(API, err)
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed response", Cause: errTrailing}
	}
	return rs, nil
}
