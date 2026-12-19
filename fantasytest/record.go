package fantasytest

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
	"unicode/utf8"

	"charm.land/fantasy/v2/internal/cassette"
)

// Recording reports whether tests should talk to real servers and write
// cassettes instead of replaying them: FANTASY_RECORD=1 is set.
func Recording() bool { return os.Getenv("FANTASY_RECORD") == "1" }

// Option configures Record and Replay.
type Option struct{ apply func(*options) }

type options struct {
	redact, ignoreHeaders, ignoreFields []string
}

func collect(opts []Option) options {
	var o options
	for _, f := range opts {
		if f.apply != nil {
			f.apply(&o)
		}
	}
	o.redact = append(slices.Clone(cassette.DefaultRedact[:]), o.redact...)
	return o
}

// Redact names JSON members, URL-encoded form fields and URL query
// parameters whose string values Record writes as "redacted", in
// requests and responses. They add to the defaults: safety_identifier,
// access_token, refresh_token, id_token, client_secret, assertion,
// client_assertion, subject_token, actor_token, password, code_verifier,
// device_code and api_key, plus code in form bodies and query strings.
// Replay redacts the requests it receives the same way before
// comparing, so pass Record and Replay the same Redact list.
func Redact(names ...string) Option {
	return Option{func(o *options) { o.redact = append(o.redact, names...) }}
}

// IgnoreHeaders names headers that Record leaves out of the cassette and
// Replay leaves out of the comparison, for credentials Record does not
// recognize or values that change per run. Names are case-insensitive.
func IgnoreHeaders(names ...string) Option {
	return Option{func(o *options) { o.ignoreHeaders = append(o.ignoreHeaders, names...) }}
}

// IgnoreFields names JSON request body fields that Replay leaves out of
// the comparison, for values that change per run. A path is member names
// from the root joined by dots, with [n] for an array index:
// "metadata.user_id", "messages[0].content"; "*" and [*] match any member
// or element. Record ignores it.
func IgnoreFields(paths ...string) Option {
	return Option{func(o *options) { o.ignoreFields = append(o.ignoreFields, paths...) }}
}

// Record returns a transport that sends requests through next (nil means
// http.DefaultTransport) and, when the test ends, writes every request
// and response to the cassette at path, creating its directory. A test
// that failed or skipped writes nothing, so a broken run never replaces
// a good recording.
//
// What the cassette leaves out:
//   - known credential headers, and any header whose name looks like one:
//     containing auth, apikey, jwt, bearer, csrf, secret or passw, or
//     with a segment (split on -, _ and .) that is session, cookie,
//     signature, credential or assertion or ends in key or token, except
//     token counts and limits (X-Ratelimit-Token-Limit);
//   - userinfo in URLs, and the values of query parameters named like
//     credentials (key, api-key, sig, sessiontoken, code) or by Redact;
//   - the string values of the Redact names in JSON and URL-encoded form
//     bodies.
//
// Binary and multipart bodies are kept as they are: redact those
// yourself before they reach Record. Pass IgnoreHeaders for credential
// headers whose names give no hint.
func Record(t testing.TB, path string, next http.RoundTripper, opts ...Option) http.RoundTripper {
	t.Helper()
	o := collect(opts)
	rec := &cassette.Recorder{Next: next, Redact: o.redact, Drop: o.ignoreHeaders}
	t.Cleanup(func() {
		// A skip after a real exchange (an API that rejects a feature)
		// is an outcome worth replaying; a skip before any is not.
		if t.Failed() || t.Skipped() && rec.Len() == 0 {
			t.Logf("fantasytest: not writing %s: the test failed or skipped before any request", path)
			return
		}
		if err := rec.Save(path); err != nil {
			t.Errorf("fantasytest: save cassette: %v", err)
		}
	})
	return rec
}

// Replay returns a transport that answers requests with the responses in
// the cassette at path, in recorded order. A missing cassette fails the
// test: record it with FANTASY_RECORD=1.
//
// When the test ends, Replay fails it unless the requests it received
// match the recorded ones: as many, each with the same method, URL and
// headers, and the same body, JSON compared as values. Credentials are
// scrubbed from both sides first, as Record scrubs them; IgnoreHeaders
// and IgnoreFields leave out more. A request beyond the recording gets
// an error instead of a response.
func Replay(t testing.TB, path string, opts ...Option) http.RoundTripper {
	t.Helper()
	o := collect(opts)
	is, err := cassette.Load(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("fantasytest: no cassette %s; record it with FANTASY_RECORD=1", path)
	}
	if err != nil {
		t.Fatalf("fantasytest: load cassette: %v", err)
	}
	s := &spy{next: cassette.NewReplayer(is)}
	t.Cleanup(func() {
		t.Helper()
		checkRequests(t, path, s.sent(), is, &o)
	})
	return s
}

type sentRequest struct {
	method, url string
	header      http.Header
	body        []byte
}

// spy keeps what the client sent, before the recorder or replayer reads
// the body.
type spy struct {
	next http.RoundTripper
	mu   sync.Mutex
	reqs []sentRequest
}

func (s *spy) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, sentRequest{req.Method, req.URL.String(), req.Header.Clone(), body})
	s.mu.Unlock()
	return s.next.RoundTrip(req)
}

func (s *spy) sent() []sentRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reqs)
}

func (s *spy) bodies() [][]byte {
	var out [][]byte
	for _, r := range s.sent() {
		out = append(out, r.body)
	}
	return out
}

// checkRequests compares what replay sent with what was recorded. Both
// sides are scrubbed, so cassettes recorded before a scrubbing rule
// existed still match.
func checkRequests(t testing.TB, path string, sent []sentRequest, rec []cassette.Interaction, o *options) {
	t.Helper()
	if len(sent) != len(rec) {
		t.Errorf("%s: sent %d requests, cassette has %d", path, len(sent), len(rec))
	}
	for i := range min(len(sent), len(rec)) {
		s, r := &sent[i], &rec[i].Request
		if su, ru := cassette.ScrubURL(s.url, o.redact...), cassette.ScrubURL(r.URL, o.redact...); s.method != r.Method || su != ru {
			t.Errorf("request %d: %s %s, recorded %s %s", i, s.method, su, r.Method, ru)
		}
		if got, want := cassette.Scrub(s.header, o.ignoreHeaders...), cassette.Scrub(canonical(r.Headers), o.ignoreHeaders...); !reflect.DeepEqual(got, want) {
			t.Errorf("request %d headers:\n got %v\nwant %v", i, got, want)
		}
		ct := s.header.Get("Content-Type")
		got, want := s.body, []byte(r.Body)
		if len(r.Body64) > 0 {
			want = r.Body64
		} else if utf8.Valid(got) {
			got, want = cassette.RedactBody(got, ct, o.redact), cassette.RedactBody(want, ct, o.redact)
		}
		for _, d := range cassette.BodyDiff(got, want, o.ignoreFields...) {
			t.Errorf("request %d body: %s", i, d)
		}
	}
}

func canonical(h map[string][]string) http.Header {
	out := make(http.Header, len(h))
	for k, v := range h {
		out[http.CanonicalHeaderKey(k)] = v
	}
	return out
}
