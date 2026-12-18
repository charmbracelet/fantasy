package cassette

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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

// DefaultRedact names the response body members a Recorder redacts by
// default: the ChatGPT backend echoes the user's id as safety_identifier.
var DefaultRedact = [...]string{"safety_identifier"}

// Recorder is an http.RoundTripper that forwards requests and records
// each interaction, with credentials removed.
type Recorder struct {
	Next http.RoundTripper
	// Redact names JSON members whose string values are recorded as
	// "redacted" in text response bodies (JSON or SSE); nil means
	// DefaultRedact. Binary bodies are left alone: their framing carries
	// lengths and checksums. Request bodies are kept, since replay
	// compares them with what the client sends.
	Redact []string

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
		names := r.Redact
		if names == nil {
			names = DefaultRedact[:]
		}
		in.Response.Body = string(Redact(rb, names))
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

// Redact returns b with the string value of every member named in names
// replaced by "redacted". Names are compared decoded, so an escaped key
// ("safety\u005fidentifier") matches too. b is one JSON value or SSE
// framing around one JSON value per line; anything else is left alone.
func Redact(b []byte, names []string) []byte {
	if len(names) == 0 {
		return b
	}
	if jsontext.Value(b).IsValid(jsontext.AllowDuplicateNames(true)) {
		return redactValue(b, names)
	}
	var out []byte
	for line := range bytes.SplitAfterSeq(b, []byte("\n")) {
		body := bytes.TrimRight(line, "\r\n")
		if i := bytes.IndexAny(body, "{["); i >= 0 && jsontext.Value(body[i:]).IsValid(jsontext.AllowDuplicateNames(true)) {
			out = append(out, line[:i]...)
			out = append(out, redactValue(body[i:], names)...)
			out = append(out, line[len(body):]...)
			continue
		}
		out = append(out, line...)
	}
	return out
}

// redactValue redacts one valid JSON value, splicing at the offsets the
// decoder reports so everything else keeps its bytes.
func redactValue(v []byte, names []string) []byte {
	d := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	var out []byte
	last := 0
	for {
		k := d.PeekKind()
		if k == 0 {
			break
		}
		if depth := d.StackDepth(); depth > 0 && k == '"' {
			if kind, n := d.StackIndex(depth); kind == '{' && n%2 == 0 {
				t, err := d.ReadToken()
				if err != nil {
					return v
				}
				if slices.Contains(names, t.String()) && d.PeekKind() == '"' {
					val, err := d.ReadValue()
					if err != nil {
						return v
					}
					end := int(d.InputOffset())
					out = append(append(out, v[last:end-len(val)]...), `"redacted"`...)
					last = end
				}
				continue
			}
		}
		var err error
		if k == '{' || k == '[' || k == '}' || k == ']' {
			_, err = d.ReadToken()
		} else {
			_, err = d.ReadValue()
		}
		if err != nil {
			return v
		}
	}
	if out == nil {
		return v
	}
	return append(out, v[last:]...)
}
