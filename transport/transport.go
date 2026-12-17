// Package transport is the HTTP layer shared by the api packages: posting
// a request body, authorizing it, and turning failures into fantasy.Error.
package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"charm.land/fantasy/v2"
)

// Authorizer adds credentials to a request. It sees the final body so
// signing schemes like SigV4 can hash it.
type Authorizer interface {
	Authorize(ctx context.Context, req *http.Request, body []byte) error
}

// AuthFunc adapts a function to Authorizer.
type AuthFunc func(ctx context.Context, req *http.Request, body []byte) error

func (f AuthFunc) Authorize(ctx context.Context, req *http.Request, body []byte) error {
	return f(ctx, req, body)
}

// Bearer authorizes with "Authorization: Bearer key".
func Bearer(key string) Authorizer { return Header("Authorization", "Bearer "+key) }

// Header authorizes by setting one header, e.g. "x-api-key".
func Header(name, value string) Authorizer {
	return AuthFunc(func(_ context.Context, req *http.Request, _ []byte) error {
		req.Header.Set(name, value)
		return nil
	})
}

// Client posts request bodies to one API endpoint.
type Client struct {
	BaseURL string
	// HTTP is the client to use; nil means http.DefaultClient.
	HTTP *http.Client
	// Header is sent with every request.
	Header http.Header
	// Auth, if set, authorizes every request.
	Auth Authorizer
}

// Post sends body to BaseURL+path and returns the response if it is 2xx.
// Any other status is read (up to 1 MiB) and returned as *StatusError for
// the api package to classify. Network failures come back as
// *fantasy.Error with Kind ErrTransient or ErrCanceled.
func (c *Client) Post(ctx context.Context, api, path string, body []byte, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api, Cause: err}
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range c.Header {
		req.Header[k] = v
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if c.Auth != nil {
		if err := c.Auth.Authorize(ctx, req, body); err != nil {
			return nil, &fantasy.Error{Kind: fantasy.ErrAuth, API: api, Cause: err}
		}
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, NetError(api, err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return nil, &StatusError{Status: resp.StatusCode, Header: resp.Header, Body: b}
}

// StatusError is a non-2xx response, before the api package has parsed
// its body.
type StatusError struct {
	Status int
	Header http.Header
	Body   []byte
}

func (e *StatusError) Error() string { return "http status " + strconv.Itoa(e.Status) }

// Classify turns a StatusError into a fantasy.Error. The api package passes
// the provider's error code, type and message from the body; Classify maps
// the status, then lets a recognized code refine the kind.
func (e *StatusError) Classify(api, code, message string, kinds map[string]fantasy.ErrorKind) *fantasy.Error {
	fe := &fantasy.Error{
		Kind:       statusKind(e.Status),
		API:        api,
		Status:     e.Status,
		Code:       code,
		Message:    message,
		RequestID:  requestID(e.Header),
		RetryAfter: RetryAfter(e.Header, time.Now()),
		Header:     e.Header,
		Body:       e.Body,
	}
	if k, ok := kinds[code]; ok {
		fe.Kind = k
	}
	if fe.Message == "" {
		fe.Message = http.StatusText(e.Status)
	}
	return fe
}

func statusKind(status int) fantasy.ErrorKind {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return fantasy.ErrAuth
	case status == http.StatusNotFound:
		return fantasy.ErrNotFound
	case status == http.StatusTooManyRequests:
		return fantasy.ErrRateLimit
	case status == http.StatusPaymentRequired:
		return fantasy.ErrQuota
	case status == http.StatusRequestEntityTooLarge:
		return fantasy.ErrContextOverflow
	case status == http.StatusServiceUnavailable, status == 529:
		return fantasy.ErrOverloaded
	case status == http.StatusRequestTimeout, status >= 500:
		return fantasy.ErrTransient
	case status >= 400:
		return fantasy.ErrInvalidRequest
	}
	return fantasy.ErrUnknown
}

// NetError classifies an error from sending a request or reading a stream.
func NetError(api string, err error) *fantasy.Error {
	if fe, ok := errors.AsType[*fantasy.Error](err); ok {
		return fe
	}
	kind := fantasy.ErrTransient
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		kind = fantasy.ErrCanceled
	}
	return &fantasy.Error{Kind: kind, API: api, Cause: err}
}

// RetryAfter reads retry-after-ms, then Retry-After (seconds or an HTTP
// date), relative to now. It returns 0 when neither is usable.
func RetryAfter(h http.Header, now time.Time) time.Duration {
	if ms, err := strconv.ParseFloat(h.Get("Retry-After-Ms"), 64); err == nil && ms > 0 {
		return time.Duration(ms * float64(time.Millisecond))
	}
	v := h.Get("Retry-After")
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil && s > 0 {
		return time.Duration(s * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

func requestID(h http.Header) string {
	for _, k := range [...]string{"X-Request-Id", "Request-Id", "X-Amzn-Requestid", "Cf-Ray"} {
		if v := h.Get(k); v != "" {
			return v
		}
	}
	return ""
}
