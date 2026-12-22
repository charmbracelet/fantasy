// Package transport is the HTTP layer shared by the api packages: posting
// a request body, authorizing it, and turning failures into fantasy.Error.
package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

// Authorize calls f.
func (f AuthFunc) Authorize(ctx context.Context, req *http.Request, body []byte) error {
	return f(ctx, req, body)
}

// Bearer authorizes with "Authorization: Bearer key". An empty key
// authorizes nothing: it returns nil, so no "Bearer " header is sent.
func Bearer(key string) Authorizer {
	if key == "" {
		return nil
	}
	return Header("Authorization", "Bearer "+key)
}

// Header authorizes by setting one header, e.g. "x-api-key". An empty
// value authorizes nothing: it returns nil, so no empty header is sent.
func Header(name, value string) Authorizer {
	if value == "" {
		return nil
	}
	return AuthFunc(func(_ context.Context, req *http.Request, _ []byte) error {
		req.Header.Set(name, value)
		return nil
	})
}

// Client posts request bodies to one API endpoint.
type Client struct {
	BaseURL string
	// HTTP is the client to use; nil means http.DefaultClient. Unless it
	// sets CheckRedirect, redirects to another origin are not followed:
	// Go forwards custom headers such as x-api-key across hosts. A custom
	// RoundTripper's response bodies must unblock a pending Read on Close:
	// that is how a read for trailers, or of a refused reply before a
	// resend, is bounded.
	HTTP *http.Client
	// Header is sent with every request a model makes: the api packages
	// merge it with fantasy.Request.Header, which wins, before
	// Adapter.Prepare. Post does not add it.
	Header http.Header
	// Auth, if set, authorizes every request.
	Auth Authorizer
	// Compress, if set, encodes request bodies. It runs before Auth so a
	// signature covers the bytes and Content-Encoding actually sent.
	Compress Compressor
}

// Post sends body to BaseURL+path and returns the response if it is 2xx.
// header, whose keys must be canonical, is every header to send except
// Content-Type, which defaults to application/json, and what Compress and
// Auth add. It is the caller's to prepare: Post does not add c.Header, so
// a member Adapter.Prepare removed stays removed.
//
// Any other status is read (up to 1 MiB) and returned as *StatusError for
// the api package to classify. Network failures come back as
// *fantasy.Error with Kind ErrTransient or ErrCanceled.
//
// BaseURL must be an absolute http or https URL with no query or
// fragment, and path must begin with "/"; anything else is rejected
// before anything is sent, as *fantasy.Error with Kind ErrInvalidRequest.
// A query or fragment on BaseURL is rejected rather than sent: the
// request URL is BaseURL + path, so "https://example.com/v1?api=1" +
// "/x" would send the mangled "/v1?api=1/x".
//
// release, if non-nil, is called exactly once when the transport no
// longer reads body, so the caller may reuse its buffer: after the HTTP
// client has closed every request body it made over body (which may be
// after Post returns, when the server answers before the upload ends) and
// after the last attempt. This relies on the RoundTripper contract that
// request bodies are always closed.
//
// A compressed body answered with 415 (RFC 7694: unsupported content
// coding, decided before any work) falls back: the next compressor in a
// Chain, or the plain body; servers must answer 415, not 400, to an
// encoding they cannot read. A generic 400 is never replayed: it may be
// about the request itself. The only other resend is one an Observer asks
// for on a 400 or 415, such as a dictionary miss, and a Chain keeps at
// most one of those before advancing, then falls to plain, so a persistent
// 415 is bounded.
func (c *Client) Post(ctx context.Context, api, path string, body []byte, header http.Header, release func()) (*http.Response, error) {
	// Post holds one reference until it stops attempting; every reader
	// over body holds another until the HTTP client closes it.
	ref := &bodyRef{release: release}
	ref.n.Store(1)
	defer ref.drop()
	if err := checkTarget(c.BaseURL, path); err != nil {
		return nil, &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api, Message: err.Error()}
	}
	// pending is a body nothing else would close: a request's not yet
	// handed to the HTTP client, or a response's not yet returned. This
	// runs if Compress, Auth or an Observer panics.
	var pending io.Closer
	defer func() {
		if pending != nil {
			_ = pending.Close()
		}
	}()
	hc := c.HTTP
	switch {
	case hc == nil:
		hc = defaultHTTP
	case hc.CheckRedirect == nil:
		cp := *hc
		cp.CheckRedirect = sameOrigin
		hc = &cp
	}
	url := strings.TrimSuffix(c.BaseURL, "/") + path
	comp := c.Compress
	obs, _ := comp.(Observer)
	retried := false // an Observer already asked for its one resend
	var resp *http.Response
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
		if err != nil {
			// Do not wrap err: *url.Error prints the URL, including any
			// password in its userinfo, which must stay out of the
			// error returned to the caller.
			return nil, &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api, Message: "invalid URL"}
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range header {
			req.Header[k] = v
		}
		sent, encoded, owner := body, false, ref
		var rest Compressor // to try if the server refuses this coding
		// A caller-set Content-Encoding means the body is already encoded.
		if req.Header.Get("Content-Encoding") == "" {
			for m := comp; m != nil; m = rest {
				rest = nil
				if ch, ok := m.(interface {
					split() (Compressor, Compressor)
				}); ok {
					m, rest = ch.split()
				}
				if out, enc, ok := m.Compress(req, body); ok {
					sent, encoded, owner = out, true, nil
					req.Header.Set("Content-Encoding", enc)
					break
				}
			}
		}
		setBody(req, sent, owner)
		pending = req.Body
		if c.Auth != nil {
			if err := c.Auth.Authorize(ctx, req, sent); err != nil {
				kind := fantasy.ErrAuth
				if ctx.Err() != nil {
					kind = fantasy.ErrCanceled // credentials were not rejected
				}
				return nil, &fantasy.Error{Kind: kind, API: api, Cause: err}
			}
		}
		pending = nil
		resp, err = hc.Do(req)
		if err != nil {
			return nil, doError(ctx, api, err)
		}
		retry := false
		if obs != nil {
			pending = resp.Body // Observe may panic
			retry = obs.Observe(req, body, resp)
			pending = nil
		}
		// The Observer may ask for a 400 or 415 to be resent (a dictionary
		// miss); a compressed body answered 415 is resent whatever it says,
		// since the server refused the coding before any work (RFC 7694).
		resend := encoded && (resp.StatusCode == http.StatusUnsupportedMediaType ||
			retry && resp.StatusCode == http.StatusBadRequest)
		if !resend {
			break
		}
		drain(resp.Body)
		if retry && !retried {
			retried = true
		} else {
			// A plain 415 means the server cannot read the coding, and a
			// second rejection after the Observer's resend means trying
			// again is futile: move to the next compressor, or plain once
			// the chain is done. Only one Observer resend happens per
			// request, so every further rejection advances a member and
			// reaches plain: a server answering 415 forever cannot loop.
			comp = rest
		}
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close() //nolint:errcheck // best effort
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return nil, &StatusError{Status: resp.StatusCode, Header: resp.Header, Body: b}
}

// drainWait is how long drain gives a refused request's reply to end.
const drainWait = 250 * time.Millisecond

// drain reads and closes a reply that is not wanted, so the connection is
// reused for the resend. A server may hold the body open after its status:
// closing it stops a read still waiting (see Client.HTTP).
func drain(body io.ReadCloser) {
	t := time.AfterFunc(drainWait, func() { _ = body.Close() })
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 64<<10))
	t.Stop()
	_ = body.Close()
}

var (
	errBaseURL      = errors.New("BaseURL must be an absolute http or https URL")
	errBaseQuery    = errors.New("BaseURL must not have a query")
	errBaseFragment = errors.New("BaseURL must not have a fragment")
	errPathSlash    = errors.New("path must begin with /")
	errRedirects    = errors.New("stopped after 10 redirects")
)

// checkTarget reports a BaseURL or path that cannot make a request URL.
func checkTarget(baseURL, path string) error {
	u, err := url.Parse(baseURL)
	if err != nil || u.Opaque != "" {
		return errBaseURL
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errBaseURL
	}
	// The request URL is BaseURL + path, so a query or fragment would
	// swallow the path or move it into the fragment.
	if strings.Contains(baseURL, "?") {
		return errBaseQuery
	}
	if strings.Contains(baseURL, "#") {
		return errBaseFragment
	}
	if path == "" || path[0] != '/' {
		return errPathSlash
	}
	return nil
}

// defaultHTTP is http.DefaultClient that stays on the original origin.
var defaultHTTP = &http.Client{CheckRedirect: sameOrigin}

// sameOrigin follows redirects only within the first request's scheme and
// host, so credentials in custom headers never reach another server. A
// cross-origin redirect is returned to the caller as the 3xx response.
func sameOrigin(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errRedirects
	}
	if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
		return http.ErrUseLastResponse
	}
	return nil
}

// setBody gives req a body over b; readers count against ref when b is
// the caller's buffer.
func setBody(req *http.Request, b []byte, ref *bodyRef) {
	req.ContentLength = int64(len(b))
	if len(b) == 0 {
		req.Body, req.GetBody = http.NoBody, nil
		return
	}
	open := func() (io.ReadCloser, error) {
		if ref == nil {
			return io.NopCloser(bytes.NewReader(b)), nil
		}
		ref.n.Add(1)
		r := &refReader{ref: ref}
		r.r.Reset(b)
		return r, nil
	}
	req.Body, _ = open()
	req.GetBody = open
}

// bodyRef calls release when its count drops to zero, which happens once:
// Post's own reference outlives every GetBody call.
type bodyRef struct {
	n       atomic.Int32
	release func()
}

func (r *bodyRef) drop() {
	if r.n.Add(-1) == 0 && r.release != nil {
		r.release()
	}
}

// refReader is a request body over the caller's buffer. HTTP/2 may close
// it while still reading it, so the lock keeps Close from releasing the
// buffer under a Read, and a Read after Close fails. It has no WriteTo,
// which would read the buffer outside the lock.
type refReader struct {
	mu     sync.Mutex
	r      bytes.Reader
	ref    *bodyRef
	closed bool
}

func (r *refReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, io.ErrClosedPipe
	}
	return r.r.Read(p)
}

func (r *refReader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.closed = true
		r.ref.drop()
	}
	return nil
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
// the provider's error code and message from the body; Classify maps the
// status and reads the request id and retry delay from the headers, and the
// api package refines Kind from the code afterwards.
func (e *StatusError) Classify(api, code, message string) *fantasy.Error {
	fe := &fantasy.Error{
		Kind:       statusKind(e.Status),
		API:        api,
		Status:     e.Status,
		Code:       code,
		Message:    message,
		RequestID:  RequestID(e.Header),
		RetryAfter: retryAfter(e.Header, time.Now()),
		Header:     e.Header,
		Body:       e.Body,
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

// NetError classifies an error from sending a request or reading a
// stream: ErrCanceled when the caller's context ended, ErrTransient for
// anything else, including an http.Client.Timeout. Without the context it
// tells the two apart by the error: a caller's deadline wraps
// context.DeadlineExceeded itself, while net/http's own timeouts only
// claim to match it through an Is method. A *fantasy.Error passes through.
func NetError(api string, err error) *fantasy.Error {
	if fe, ok := errors.AsType[*fantasy.Error](err); ok {
		return fe
	}
	kind := fantasy.ErrTransient
	if errors.Is(err, context.Canceled) || wrapsDeadline(err) {
		kind = fantasy.ErrCanceled
	}
	return &fantasy.Error{Kind: kind, API: api, Cause: err}
}

// doError classifies a failed request knowing its context, which also
// catches a caller's deadline that net/http reports as its own timeout
// (a dial cut short).
func doError(ctx context.Context, api string, err error) *fantasy.Error {
	fe := NetError(api, err)
	if ctx.Err() != nil && fe.Cause == err {
		fe.Kind = fantasy.ErrCanceled
	}
	return fe
}

// wrapsDeadline reports whether context.DeadlineExceeded itself is in
// err's chain of single wrappers, not just an error whose Is method
// matches it.
func wrapsDeadline(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if err == context.DeadlineExceeded {
			return true
		}
	}
	return false
}

// maxRetryAfter caps a server's retry hint so a huge or infinite value
// cannot overflow time.Duration.
const maxRetryAfter = 24 * time.Hour

// retryAfter reads retry-after-ms, then Retry-After (seconds or an HTTP
// date), relative to now. It returns 0 when neither is usable.
func retryAfter(h http.Header, now time.Time) time.Duration {
	if ms, err := strconv.ParseFloat(h.Get("Retry-After-Ms"), 64); err == nil && ms > 0 {
		return clampRetryAfter(ms, time.Millisecond)
	}
	v := h.Get("Retry-After")
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil && s > 0 {
		return clampRetryAfter(s, time.Second)
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return min(t.Sub(now), maxRetryAfter)
	}
	return 0
}

// clampRetryAfter converts a positive count of unit to a Duration, capped
// at maxRetryAfter before the float-to-int conversion can overflow.
func clampRetryAfter(v float64, unit time.Duration) time.Duration {
	if v >= float64(maxRetryAfter/unit) {
		return maxRetryAfter
	}
	return time.Duration(v * float64(unit))
}

// requestIDHeaders are where the APIs put the request id, most specific
// first: OpenAI and most servers, Anthropic, OpenAI's alternate, AWS,
// Azure API Management, then Cloudflare's ray id as a last resort.
var requestIDHeaders = [...]string{"X-Request-Id", "Request-Id", "X-Oai-Request-Id", "X-Amzn-Requestid", "Apim-Request-Id", "Cf-Ray"}

// RequestID returns the request id of a response from its headers, for
// fantasy.Error.RequestID; Classify sets it on status errors, and api
// packages call it for errors sent inside a stream.
func RequestID(h http.Header) string {
	for _, k := range requestIDHeaders {
		if v := h.Get(k); v != "" {
			return v
		}
	}
	return ""
}
