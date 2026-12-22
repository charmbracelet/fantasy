package generatecontent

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
	// Name is the provider's name ("openrouter", "bedrock"), which
	// Describe reports as Description.Provider. It changes nothing sent.
	Name string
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
	return fantasy.Description{Provider: c.Adapter.Name, API: API, BaseURL: c.Transport.BaseURL}
}

// New returns a client for the Gemini API authorized with apiKey. An
// empty apiKey sends no x-goog-api-key header.
func New(apiKey string) *Client {
	return &Client{Transport: transport.Client{BaseURL: DefaultBaseURL, Auth: transport.Header("x-goog-api-key", apiKey)}}
}

// checkModel refuses a model name that could inject into the request path
// or query. Path splices model into the URL path, so a name carrying a
// separator, percent-escape, dot segment or control byte is refused with
// ErrInvalidRequest naming model rather than sent.
func checkModel(model string) error {
	if model == "" {
		return invalid("model", "a model is required")
	}
	for i := 0; i < len(model); i++ {
		switch c := model[i]; {
		case c < 0x20 || c == 0x7f:
			return invalid("model", "a model must not contain control bytes")
		case c == '?' || c == '#' || c == '%' || c == ':' || c == '\\':
			return invalid("model", "a model must not contain URL separators or escapes")
		}
	}
	for _, seg := range strings.Split(model, "/") {
		if seg == "." || seg == ".." {
			return invalid("model", "a model must not contain . or .. path segments")
		}
	}
	return nil
}

// Path is the streaming path for model. A bare id goes under models/; a
// resource name (tunedModels/x, models/x) is used as given. A model that
// could alter the path or query yields ""; send refuses it first with
// ErrInvalidRequest.
func Path(model string) string {
	if checkModel(model) != nil {
		return ""
	}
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
		s := newStream(req.Model, resp, req.CaptureExtra)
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
		rs, err := decodeReplies(bytes.NewReader(reply), s.capture)
		if err != nil {
			yield(fantasy.Event{}, s.fail(err))
			return
		}
		s.replay(rs, yield)
	}
}

func (c *Client) send(ctx context.Context, req *fantasy.Request) (*http.Response, error) {
	if err := checkModel(req.Model); err != nil {
		return nil, err
	}
	w, err := NewRequest(req, &c.Options)
	if err != nil {
		return nil, err
	}
	h := wire.MergeHeader(make(http.Header, len(c.Transport.Header)+len(req.Header)), c.Transport.Header, req.Header)
	call := Call{Src: req, Request: w, Header: h, Path: Path(w.Model)}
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

// decodeReplies reads a JSON body: one Response, or an array of them.
// capture is Request.CaptureExtra: it adds ResponseInfo.Extra capture to
// each reply.
func decodeReplies(body io.Reader, capture bool) ([]Response, error) {
	h := &wire.Head{R: body}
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
		return nil, &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed response", Cause: jsonr.ErrTrailing}
	}
	return rs, nil
}
