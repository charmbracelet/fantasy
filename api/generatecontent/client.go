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

// Adapter retargets the client at a host that speaks this API's payloads
// with a different path, body or auth (Vertex AI).
type Adapter struct {
	// Prepare edits the wire request w and headers before the body is
	// encoded, and returns the path to POST to; empty means Path(model).
	// src is the request w was converted from, for typed options.
	Prepare func(ctx context.Context, src *fantasy.Request, w *Request, header http.Header) (path string, err error)
	// Events reads a 2xx streaming body; nil means SSE. A 2xx body with
	// Content-Type application/json is always one Response or an array.
	Events func(body io.Reader) sse.Source
	// Error classifies a non-2xx response; nil means the google.rpc.Status
	// body.
	Error func(*transport.StatusError) *fantasy.Error
}

// Client is a fantasy.Model for the generateContent API.
type Client struct {
	transport.Client
	Adapter Adapter
}

var (
	_ fantasy.Model     = (*Client)(nil)
	_ fantasy.Describer = (*Client)(nil)
)

// Describe implements fantasy.Describer.
func (c *Client) Describe() fantasy.Description {
	return fantasy.Description{API: API, BaseURL: c.BaseURL}
}

// New returns a client for the Gemini API authorized with apiKey.
func New(apiKey string) *Client {
	return &Client{Client: transport.Client{BaseURL: DefaultBaseURL, Auth: transport.Header("x-goog-api-key", apiKey)}}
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
		s := newStream(req.Model, resp)
		switch {
		case jsonw.IsJSON(resp.Header):
			rs, err := decodeReplies(resp.Body)
			if err != nil {
				yield(fantasy.Event{}, err)
				return
			}
			s.replay(rs, yield)
		case c.Adapter.Events != nil:
			s.run(c.Adapter.Events(resp.Body), yield)
		default:
			s.run(sse.NewReader(resp.Body), yield)
		}
	}
}

func (c *Client) send(ctx context.Context, req *fantasy.Request) (*http.Response, error) {
	if req.Model == "" {
		return nil, invalid("model", "a model is required")
	}
	w, err := NewRequest(req)
	if err != nil {
		return nil, err
	}
	h := make(http.Header, len(c.Header)+len(req.Headers))
	for k, v := range c.Header {
		h[http.CanonicalHeaderKey(k)] = v
	}
	for k, v := range req.Headers {
		h[http.CanonicalHeaderKey(k)] = v
	}
	path := Path(w.Model)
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
	tc.Header = nil // already in h
	resp, err := tc.Post(ctx, API, path, body, h, release)
	if err != nil {
		if se, ok := errors.AsType[*transport.StatusError](err); ok && c.Adapter.Error != nil {
			return nil, c.Adapter.Error(se)
		}
		return nil, statusError(err)
	}
	return resp, nil
}

// decodeReplies reads a JSON body: one Response, or an array of them.
func decodeReplies(body io.Reader) ([]Response, error) {
	d := jsontext.NewDecoder(body, jsontext.AllowDuplicateNames(true))
	var rs []Response
	var err error
	if d.PeekKind() == '[' {
		err = array(d, func() error {
			var r Response
			err := r.UnmarshalJSONFrom(d)
			rs = append(rs, r)
			return err
		})
	} else {
		var r Response
		err = r.UnmarshalJSONFrom(d)
		rs = append(rs, r)
	}
	if err != nil {
		return nil, transport.NetError(API, err)
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed response", Cause: errTrailing}
	}
	return rs, nil
}
