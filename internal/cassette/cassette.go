// Package cassette replays HTTP interactions recorded by fantasy v1's
// provider tests. The JSON files under testdata/cassettes were converted
// from v1's VCR yaml.
package cassette

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
)

// Interaction is one recorded request and its response.
type Interaction struct {
	Request struct {
		Method  string              `json:"method"`
		URL     string              `json:"url"`
		Headers map[string][]string `json:"headers"`
		Body    string              `json:"body"`
		// Body64 holds binary bodies (compressed requests) that are not valid UTF-8.
		Body64 []byte `json:"body_base64,omitzero"`
	} `json:"request"`
	Response struct {
		Code    int                 `json:"code"`
		Headers map[string][]string `json:"headers"`
		Body    string              `json:"body"`
		// Body64 holds binary bodies (AWS eventstream) that are not valid UTF-8.
		Body64 []byte `json:"body_base64,omitzero"`
	} `json:"response"`
}

// IsStream reports whether the response is an event stream.
func (i *Interaction) IsStream() bool {
	for k, v := range i.Response.Headers {
		if strings.EqualFold(k, "Content-Type") && len(v) > 0 {
			return strings.Contains(v[0], "event-stream") || strings.Contains(v[0], "eventstream")
		}
	}
	return false
}

// Load reads a converted cassette.
func Load(path string) ([]Interaction, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var is []Interaction
	return is, json.Unmarshal(b, &is)
}

// Replayer is an http.RoundTripper that answers requests with recorded
// responses, in order. Sent holds the bodies it received, for comparing
// against the recorded requests.
type Replayer struct {
	mu           sync.Mutex
	interactions []Interaction
	next         int
	Sent         [][]byte
}

// NewReplayer returns a Replayer over is.
func NewReplayer(is []Interaction) *Replayer { return &Replayer{interactions: is} }

func (r *Replayer) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.next >= len(r.interactions) {
		return nil, fmt.Errorf("cassette: unexpected request %d to %s", r.next, req.URL)
	}
	in := &r.interactions[r.next]
	r.next++
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body.Close()
	}
	r.Sent = append(r.Sent, body)
	h := make(http.Header, len(in.Response.Headers))
	for k, v := range in.Response.Headers {
		h[http.CanonicalHeaderKey(k)] = v
	}
	return &http.Response{
		StatusCode: in.Response.Code,
		Header:     h,
		Body:       io.NopCloser(bytes.NewReader(in.ResponseBody())),
		Request:    req,
	}, nil
}

// ResponseBody returns the recorded response bytes.
func (i *Interaction) ResponseBody() []byte {
	// Recordings made before omitzero carry an empty body_base64.
	if len(i.Response.Body64) > 0 {
		return i.Response.Body64
	}
	return []byte(i.Response.Body)
}
