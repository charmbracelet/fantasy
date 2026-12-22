// Package cassette records and replays HTTP interactions as JSON files.
// It is the storage under fantasytest.Record and Replay; tests that read
// recordings field by field use it directly.
package cassette

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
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

// Load reads a cassette file.
func Load(path string) ([]Interaction, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var is []Interaction
	return is, json.Unmarshal(b, &is)
}

// Replayer is an http.RoundTripper that answers requests with recorded
// responses, in order. It keeps what it received in Sent, the bodies, and
// Requests, the whole requests, for comparing against the recorded ones.
type Replayer struct {
	mu           sync.Mutex
	interactions []Interaction
	next         int
	// Sent holds the body of each request received, in order. Requests
	// has the same requests whole.
	Sent [][]byte

	sent []SentRequest
}

// SentRequest is one request a Replayer received.
type SentRequest struct {
	Method string
	URL    string
	Header http.Header
	Body   []byte
}

// Requests returns copies of the requests received so far, in order.
func (r *Replayer) Requests() []SentRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := slices.Clone(r.sent)
	for i := range out {
		out[i].Header = out[i].Header.Clone()
	}
	return out
}

// NewReplayer returns a Replayer over is.
func NewReplayer(is []Interaction) *Replayer { return &Replayer{interactions: is} }

// RoundTrip answers req with the next recorded response.
func (r *Replayer) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Every request is kept, the ones past the recording too, so a
	// caller comparing counts sees them.
	body, err := readBody(req)
	if err != nil {
		return nil, err
	}
	r.Sent = append(r.Sent, body)
	r.sent = append(r.sent, SentRequest{Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone(), Body: body})
	if r.next >= len(r.interactions) {
		return nil, fmt.Errorf("cassette: unexpected request %d to %s", r.next, req.URL)
	}
	in := &r.interactions[r.next]
	r.next++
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

// BodyDiff lists the differences between two JSON documents by path;
// bodies that are not JSON are compared byte for byte. Values at the
// ignore paths are left out on both sides (see Prune for the syntax).
func BodyDiff(got, want []byte, ignore ...string) []string {
	var g, w any
	if json.Unmarshal(got, &g) != nil || json.Unmarshal(want, &w) != nil {
		if !bytes.Equal(got, want) {
			return []string{fmt.Sprintf("got %q, want %q", got, want)}
		}
		return nil
	}
	for _, p := range ignore {
		g, w = Prune(g, p), Prune(w, p)
	}
	var diffs []string
	var walk func(path string, a, b any)
	walk = func(path string, a, b any) {
		switch bv := b.(type) {
		case map[string]any:
			av, ok := a.(map[string]any)
			if !ok {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want an object", path, short(a)))
				return
			}
			keys := slices.Sorted(maps.Keys(av))
			for k := range maps.Keys(bv) {
				if _, ok := av[k]; !ok {
					keys = append(keys, k)
				}
			}
			for _, k := range keys {
				walk(path+"."+k, av[k], bv[k])
			}
		case []any:
			av, ok := a.([]any)
			if !ok || len(av) != len(bv) {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want %s", path, short(a), short(b)))
				return
			}
			for i := range bv {
				walk(fmt.Sprintf("%s[%d]", path, i), av[i], bv[i])
			}
		default:
			if !reflect.DeepEqual(a, b) {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want %s", path, short(a), short(b)))
			}
		}
	}
	walk("$", g, w)
	return diffs
}

func short(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 200 {
		return string(b[:200]) + "..."
	}
	return string(b)
}

// Prune removes the values at path from a decoded JSON document and
// returns it. A path is member names from the root joined by dots, with
// [n] for an array index: "metadata.user_id", "messages[0].content". A
// "*" member or [*] index matches every member or element; a leading
// "$" or "$." is optional. Array elements are set to null rather than
// removed, so later indexes keep their meaning.
func Prune(v any, path string) any {
	path = strings.TrimPrefix(strings.TrimPrefix(path, "$"), ".")
	var segs []string
	for tok := range strings.SplitSeq(path, ".") {
		name, rest, _ := strings.Cut(tok, "[")
		if name != "" {
			segs = append(segs, name)
		}
		if rest != "" {
			for idx := range strings.SplitSeq(strings.TrimSuffix(rest, "]"), "][") {
				segs = append(segs, "["+idx+"]")
			}
		}
	}
	if len(segs) == 0 {
		return nil
	}
	prune(v, segs)
	return v
}

func prune(v any, segs []string) {
	seg, last := segs[0], len(segs) == 1
	if idx, ok := strings.CutPrefix(seg, "["); ok {
		arr, _ := v.([]any)
		idx = strings.TrimSuffix(idx, "]")
		for i := range arr {
			if idx != "*" && idx != strconv.Itoa(i) {
				continue
			}
			if last {
				arr[i] = nil
			} else {
				prune(arr[i], segs[1:])
			}
		}
		return
	}
	obj, _ := v.(map[string]any)
	for k, x := range obj {
		if seg != "*" && seg != k {
			continue
		}
		if last {
			delete(obj, k)
		} else {
			prune(x, segs[1:])
		}
	}
}
