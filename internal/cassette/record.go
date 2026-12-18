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

func (r *Recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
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
	resp.Body.Close()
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

// Save writes the recorded interactions to path.
func (r *Recorder) Save(path string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, err := json.Marshal(r.interactions, json.Deterministic(true))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
