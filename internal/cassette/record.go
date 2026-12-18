package cassette

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

// secretHeaders are dropped from recordings.
var secretHeaders = [...]string{
	"Authorization", "X-Api-Key", "Api-Key", "X-Amz-Security-Token",
	"Cookie", "Set-Cookie", "Anthropic-Organization-Id", "Openai-Organization",
	"X-Goog-Api-Key", "Chatgpt-Account-Id",
}

// Recorder is an http.RoundTripper that forwards requests and records
// each interaction, with credentials removed.
type Recorder struct {
	Next http.RoundTripper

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

	var in Interaction
	in.Request.Method = req.Method
	in.Request.URL = req.URL.String()
	in.Request.Headers = Scrub(req.Header)
	if utf8.Valid(body) {
		in.Request.Body = string(body)
	} else {
		in.Request.Body64 = body
	}
	in.Response.Code = resp.StatusCode
	in.Response.Headers = Scrub(resp.Header)
	if utf8.Valid(rb) {
		in.Response.Body = string(rb)
	} else {
		in.Response.Body64 = rb
	}
	r.mu.Lock()
	r.interactions = append(r.interactions, in)
	r.mu.Unlock()
	return resp, nil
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

// Scrub returns h without credential headers, as recordings store it.
func Scrub(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, v := range h {
		if secret(k) {
			continue
		}
		out[k] = v
	}
	return out
}

func secret(k string) bool {
	k = http.CanonicalHeaderKey(k)
	for _, s := range secretHeaders {
		if k == s {
			return true
		}
	}
	return strings.HasPrefix(k, "X-Amz-") && k != "X-Amzn-Requestid"
}
