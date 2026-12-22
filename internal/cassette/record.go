package cassette

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"unicode/utf8"
)

// Recorder is an http.RoundTripper that forwards requests and records
// each interaction, with credentials removed.
type Recorder struct {
	Next http.RoundTripper
	// Redact names JSON members (and form fields) whose string values are
	// recorded as "redacted" in text bodies, requests and responses; nil
	// means DefaultRedact. Binary bodies are left alone: their framing
	// carries lengths and checksums. Replay must redact what the client
	// sends the same way before comparing (RedactBody).
	Redact []string
	// Drop names more headers to leave out, beyond the credentials Scrub
	// recognizes.
	Drop []string

	mu           sync.Mutex
	interactions []Interaction
}

// RoundTrip sends req on to Next and records the exchange, redacted.
func (r *Recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := readBody(req)
	if err != nil {
		return nil, err
	}
	next := r.Next
	if next == nil {
		next = http.DefaultTransport
	}
	resp, err := next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	rb, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(rb))

	names := r.Redact
	if names == nil {
		names = DefaultRedact[:]
	}
	var in Interaction
	in.Request.Method = req.Method
	in.Request.URL = ScrubURL(req.URL.String(), names...)
	in.Request.Headers = Scrub(req.Header, r.Drop...)
	if utf8.Valid(body) {
		in.Request.Body = string(RedactBody(body, req.Header.Get("Content-Type"), names))
	} else {
		in.Request.Body64 = body
	}
	in.Response.Code = resp.StatusCode
	in.Response.Headers = Scrub(resp.Header, r.Drop...)
	if utf8.Valid(rb) {
		in.Response.Body = string(RedactBody(rb, resp.Header.Get("Content-Type"), names))
	} else {
		in.Response.Body64 = rb
	}
	r.mu.Lock()
	r.interactions = append(r.interactions, in)
	r.mu.Unlock()
	return resp, nil
}

// Len reports how many interactions were recorded.
func (r *Recorder) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.interactions)
}

// readBody reads req's body and replaces it with one over the bytes
// read, so the request can go on to the next transport. It returns nil
// for a request without a body. As http.RoundTripper requires, the
// original body is closed, whether the read succeeds or not; a read
// error is returned, not discarded.
func readBody(req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	b, err := io.ReadAll(req.Body)
	closeErr := req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return b, closeErr
}

// Save writes the recorded interactions to path atomically: it writes a
// temporary file beside it and renames that over path, so an interrupted
// run leaves an existing cassette as it was, whole, rather than cut in
// half or empty.
func (r *Recorder) Save(path string) error {
	r.mu.Lock()
	b, err := json.Marshal(r.interactions, json.Deterministic(true))
	r.mu.Unlock()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // cassettes are committed, not secret
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp.Name(), 0o644) //nolint:gosec // cassettes are committed, not secret
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
		return werr
	}
	return nil
}
