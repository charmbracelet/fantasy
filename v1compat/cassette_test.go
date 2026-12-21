package v1compat

// Cassette helpers, private to this module's tests: the JSON recordings
// under ../testdata/cassettes, replayed through an http.RoundTripper,
// with the bodies the client sent kept for comparison. The format is
// fantasy v2's internal/cassette's, but this module's path is outside
// charm.land/fantasy/v2, so Go's internal rule keeps the tests away from
// that package and this small copy serves in its place.

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// cassette is one recorded request and its response.
type cassette struct {
	Request struct {
		Method  string              `json:"method"`
		URL     string              `json:"url"`
		Headers map[string][]string `json:"headers"`
		Body    string              `json:"body"`
		// Body64 holds a binary body (AWS eventstream) that is not UTF-8.
		Body64 []byte `json:"body_base64,omitzero"`
	} `json:"request"`
	Response struct {
		Code    int                 `json:"code"`
		Headers map[string][]string `json:"headers"`
		Body    string              `json:"body"`
		// Body64 holds a binary body that is not UTF-8.
		Body64 []byte `json:"body_base64,omitzero"`
	} `json:"response"`
}

// body returns the recorded response bytes.
func (c *cassette) body() []byte {
	// Recordings made before omitzero carry an empty body_base64.
	if len(c.Response.Body64) > 0 {
		return c.Response.Body64
	}
	return []byte(c.Response.Body)
}

// loadCassette reads a cassette file.
func loadCassette(path string) ([]cassette, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var is []cassette
	return is, json.Unmarshal(b, &is)
}

// replayer answers requests with recorded responses, in order. Sent holds
// the bodies it received, for comparing against the recorded requests.
type replayer struct {
	mu   sync.Mutex
	is   []cassette
	next int
	Sent [][]byte
}

// newReplayer returns a replayer over is.
func newReplayer(is []cassette) *replayer { return &replayer{is: is} }

func (r *replayer) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Read the body before anything else; on error close it, as an
	// http.RoundTripper must, and hand the error on.
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		if cerr := req.Body.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
	}
	r.Sent = append(r.Sent, body)
	if r.next >= len(r.is) {
		return nil, fmt.Errorf("cassette: unexpected request %d to %s", r.next, req.URL)
	}
	in := &r.is[r.next]
	r.next++
	h := make(http.Header, len(in.Response.Headers))
	for k, v := range in.Response.Headers {
		h[http.CanonicalHeaderKey(k)] = v
	}
	return &http.Response{
		StatusCode: in.Response.Code,
		Header:     h,
		Body:       io.NopCloser(bytes.NewReader(in.body())),
		Request:    req,
	}, nil
}

// bodyDiff lists the differences between two JSON documents by path;
// bodies that are not JSON are compared byte for byte. Values at the
// ignore paths are left out on both sides (see prune for the syntax).
func bodyDiff(got, want []byte, ignore ...string) []string {
	var g, w any
	if json.Unmarshal(got, &g) != nil || json.Unmarshal(want, &w) != nil {
		if !bytes.Equal(got, want) {
			return []string{fmt.Sprintf("got %q, want %q", got, want)}
		}
		return nil
	}
	for _, p := range ignore {
		g, w = prune(g, p), prune(w, p)
	}
	var diffs []string
	var walk func(path string, a, b any)
	walk = func(path string, a, b any) {
		switch bv := b.(type) {
		case map[string]any:
			av, ok := a.(map[string]any)
			if !ok {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want an object", path, shortJSON(a)))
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
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want %s", path, shortJSON(a), shortJSON(b)))
				return
			}
			for i := range bv {
				walk(fmt.Sprintf("%s[%d]", path, i), av[i], bv[i])
			}
		default:
			if !reflect.DeepEqual(a, b) {
				diffs = append(diffs, fmt.Sprintf("%s: got %s, want %s", path, shortJSON(a), shortJSON(b)))
			}
		}
	}
	walk("$", g, w)
	return diffs
}

func shortJSON(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 200 {
		return string(b[:200]) + "..."
	}
	return string(b)
}

// prune removes the values at path from a decoded JSON document and
// returns it. A path is member names from the root joined by dots, with
// [n] for an array index: "metadata.user_id", "messages[0].content". A
// "*" member or [*] index matches every member or element; a leading
// "$" or "$." is optional. Array elements are set to null rather than
// removed, so later indexes keep their meaning.
func prune(v any, path string) any {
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
	pruneAt(v, segs)
	return v
}

func pruneAt(v any, segs []string) {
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
				pruneAt(arr[i], segs[1:])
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
			pruneAt(x, segs[1:])
		}
	}
}

// The helper's tests: a cassette round-trips, a request past the recording
// is an error, and bodyDiff honors ignore paths and array indexes.

func TestCassetteRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.json")
	if err := os.WriteFile(path, []byte(`[{"request":{"method":"POST","url":"http://h/v1","headers":{"Content-Type":["application/json"]},"body":"{\"a\":1}"},"response":{"code":200,"headers":{"Content-Type":["application/json"]},"body":"{\"b\":2}"}}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	is, err := loadCassette(path)
	if err != nil {
		t.Fatal(err)
	}
	rp := newReplayer(is)
	req, err := http.NewRequest("POST", "http://h/v1", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rp.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(rp.Sent) != 1 || string(rp.Sent[0]) != `{"a":1}` || len(bodyDiff(rp.Sent[0], []byte(is[0].Request.Body))) != 0 {
		t.Errorf("%d %+v %q", resp.StatusCode, rp.Sent, bodyDiff(rp.Sent[0], []byte(is[0].Request.Body)))
	}
	req2, _ := http.NewRequest("POST", "http://h/other", strings.NewReader(`{"a":3}`))
	if _, err := rp.RoundTrip(req2); err == nil {
		t.Fatal("a request past the cassette got a response")
	}
}

func TestBodyDiffIgnorePaths(t *testing.T) {
	got := []byte(`{"a":{"b":1,"c":2},"l":[{"id":"x","v":1},{"id":"y","v":2}],"n":[1,2],"not":"json"}`)
	want := []byte(`{"a":{"b":9,"c":2},"l":[{"id":"p","v":1},{"id":"q","v":2}],"n":[1,3],"not":"json"}`)
	if d := bodyDiff(got, want, "a.b", "$.l[*].id", "n[1]"); len(d) != 0 {
		t.Errorf("ignored diffs %q", d)
	}
	if d := bodyDiff(got, want, "a.*", "l[0].id"); len(d) != 2 {
		t.Errorf("partly ignored diffs %q", d)
	}
	if d := bodyDiff([]byte(`{"a":1`), []byte(`{"a":2`)); len(d) != 1 {
		t.Errorf("non-JSON: %v", d)
	}
	if d := bodyDiff([]byte("same"), []byte("same")); len(d) != 0 {
		t.Errorf("identical non-JSON: %v", d)
	}
}
