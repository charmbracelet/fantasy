package converse

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"iter"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// Adapter supplies what the Converse payloads leave to the host: the
// eventstream framing and AWS error classification (adapters/bedrock).
type Adapter struct {
	// Prepare edits the wire request w and headers before encoding and
	// returns the path to POST to; empty means Path(model, streaming). src
	// is the request w was converted from, for typed options.
	Prepare func(ctx context.Context, src *fantasy.Request, w *Request, header http.Header) (path string, err error)
	// Events reads a converse-stream body: Event is the :event-type
	// header and Data the event JSON. Nil means the client calls the
	// non-streaming /converse endpoint and replays its reply.
	Events func(body io.Reader) sse.Source
	// Error classifies a non-2xx response; nil means {"message"} plus
	// X-Amzn-ErrorType, read here.
	Error func(*transport.StatusError) *fantasy.Error
}

// Client is a fantasy.Model for the Converse API.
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

// Path is the Converse path for modelID. The id is escaped as one path
// segment, so ARNs keep their ':' and '/' inside it, as the AWS SDKs do.
func Path(modelID string, stream bool) string {
	method := "/converse"
	if stream {
		method = "/converse-stream"
	}
	return "/model/" + escapeSegment(modelID) + method
}

func escapeSegment(s string) string {
	const hex = "0123456789ABCDEF"
	var b []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			if b != nil {
				b = append(b, c)
			}
			continue
		}
		if b == nil {
			b = append(make([]byte, 0, len(s)+8), s[:i]...)
		}
		b = append(b, '%', hex[c>>4], hex[c&15])
	}
	if b == nil {
		return s
	}
	return string(b)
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
		if c.Adapter.Events != nil && !isJSON(resp.Header) {
			s.run(c.Adapter.Events(resp.Body), yield)
			return
		}
		r, err := decodeReply(resp.Body)
		if err != nil {
			yield(fantasy.Event{}, err)
			return
		}
		s.replay(r, yield)
	}
}

func (c *Client) send(ctx context.Context, req *fantasy.Request) (*http.Response, error) {
	if req.Model == "" {
		return nil, invalid("model", "a Bedrock model id is required")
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
	path := Path(w.ModelID, c.Adapter.Events != nil)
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
		if se, ok := errors.AsType[*transport.StatusError](err); ok {
			if c.Adapter.Error != nil {
				return nil, c.Adapter.Error(se)
			}
			return nil, statusError(se)
		}
		return nil, transport.NetError(API, err)
	}
	return resp, nil
}

// statusError reads Bedrock's error shape without the bedrock adapter.
func statusError(se *transport.StatusError) *fantasy.Error {
	code, _, _ := strings.Cut(se.Header.Get("X-Amzn-Errortype"), ":")
	return se.Classify(API, code, parseMessage(se.Body), nil)
}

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

// isJSON reports whether the media type is application/json: a streaming
// request answered with a plain JSON body is replayed, not framed.
func isJSON(h http.Header) bool {
	mt, _, _ := strings.Cut(h.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(mt), "application/json")
}
