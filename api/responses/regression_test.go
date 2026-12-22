package responses

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/transport"
)

// TestEncodeErrorTypedNil: a nil *fantasy.Error in an error interface
// encodes as an unknown failure, and does not hide an error joined with it.
func TestEncodeErrorTypedNil(t *testing.T) {
	var none *fantasy.Error
	unknown, _, _ := EncodeError(errors.New("x"))
	if status, _, body := EncodeError(none); status != unknown || !jsontext.Value(body).IsValid() {
		t.Errorf("typed nil: %d %s, want status %d", status, body, unknown)
	}
	quota := &fantasy.Error{Kind: fantasy.ErrQuota}
	want, _, _ := EncodeError(quota)
	if status, _, body := EncodeError(errors.Join(none, quota)); status != want {
		t.Errorf("joined with a quota error: %d %s, want status %d", status, body, want)
	}
	bad := &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Message: "say why"}
	if _, _, body := EncodeError(errors.Join(none, bad)); !strings.Contains(string(body), "say why") {
		t.Errorf("the message behind a typed nil was lost: %s", body)
	}
}

// TestEncodeErrorRedactsUpstreamDetails: the message, code and param of an
// error about the gateway's own account or upstream stay in the gateway.
func TestEncodeErrorRedactsUpstreamDetails(t *testing.T) {
	for _, kind := range []fantasy.ErrorKind{
		fantasy.ErrUnknown, fantasy.ErrAuth, fantasy.ErrRateLimit, fantasy.ErrQuota,
		fantasy.ErrOverloaded, fantasy.ErrTransient, fantasy.ErrNotFound, fantasy.ErrCanceled,
	} {
		fe := &fantasy.Error{Kind: kind, Message: "Rate limit reached in organization org-secret", Code: "code-secret", Param: "param-secret"}
		if _, _, body := EncodeError(fe); strings.Contains(string(body), "secret") {
			t.Errorf("%v: %s", kind, body)
		}
	}
	// A wrapper of an unknown kind says nothing public either.
	wrapped := &fantasy.Error{Code: "code-secret", Param: "param-secret", Cause: &fantasy.Error{Kind: fantasy.ErrInvalidRequest}}
	if _, _, body := EncodeError(wrapped); strings.Contains(string(body), "secret") {
		t.Errorf("wrapper: %s", body)
	}
}

type bodyCapture struct{ body []byte }

func (c *bodyCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.body, _ = io.ReadAll(r.Body)
	return &http.Response{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

// TestPrepareExtraNotNil: Prepare can add to Request.Extra when neither the
// request nor the client set one.
func TestPrepareExtraNotNil(t *testing.T) {
	rt := &bodyCapture{}
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: rt}}}
	c.Adapter.Prepare = func(_ context.Context, c *Call) error {
		c.Request.Extra["x_added"] = jsontext.Value("1")
		return nil
	}
	for range c.Stream(t.Context(), &fantasy.Request{Model: "m", MaxTokens: 64, Messages: []fantasy.Message{fantasy.User("hi")}}) {
	}
	if !strings.Contains(string(rt.body), `"x_added":1`) {
		t.Errorf("body %s", rt.body)
	}
}

// TestRequestOptionBeatsClientExtra: a typed field the request sets wins over
// the client's default Extra member of the same wire name; one it leaves
// zero does not, and the request's own Extra still replaces both.
func TestRequestOptionBeatsClientExtra(t *testing.T) {
	yes, no := true, false
	schema := jsontext.Value(`{"type":"object"}`)
	for _, tc := range []struct {
		name, member string
		own          Options
		want         string // what the member must contain; "" for the client's
	}{
		{"store false", "store", Options{Store: &no}, `false`},
		{"store true", "store", Options{Store: &yes}, `true`},
		{"previous response", "previous_response_id", Options{PreviousResponseID: "r"}, `"r"`},
		{"include", "include", Options{Include: []string{"i"}}, `"i"`},
		{"effort", "reasoning", Options{Effort: "max"}, `"max"`},
		{"summary", "reasoning", Options{ReasoningSummary: "concise"}, `"concise"`},
		{"verbosity", "text", Options{Verbosity: "low"}, `"verbosity":"low"`},
		{"strict output", "text", Options{StrictOutput: &yes}, `"strict":true`},
		{"max tool calls", "max_tool_calls", Options{MaxToolCalls: 3}, `3`},
		{"user", "user", Options{User: "u"}, `"u"`},
		{"safety identifier", "safety_identifier", Options{SafetyIdentifier: "s"}, `"s"`},
		{"prompt cache key", "prompt_cache_key", Options{PromptCacheKey: "k"}, `"k"`},
		{"service tier", "service_tier", Options{ServiceTier: "flex"}, `"flex"`},
		{"tools", "tools", Options{Tools: []Tool{{Type: "web_search"}}}, `"web_search"`},
		{"strict tools", "tools", Options{StrictTools: &yes}, `"strict":true`},
		{"unrelated field", "store", Options{User: "u"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &fantasy.Request{
				Model: "m", MaxTokens: 8192, Messages: []fantasy.Message{fantasy.User("hi")},
				Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortLow},
				Tools:     []fantasy.ToolSpec{{Name: "mine", Schema: schema}},
				Output:    &fantasy.OutputSchema{Name: "mine", Schema: schema},
			}
			client := &Options{Extra: map[string]jsontext.Value{tc.member: jsontext.Value(`"client"`), "x_other": jsontext.Value("1")}}
			sent := func(o Options) string {
				t.Helper()
				req.Options = []fantasy.Option{&o}
				w, err := NewRequest(req, client)
				if err != nil {
					t.Fatal(err)
				}
				b, err := json.Marshal(w)
				if err != nil {
					t.Fatal(err)
				}
				var m map[string]jsontext.Value
				if err := json.Unmarshal(b, &m); err != nil {
					t.Fatal(err)
				}
				if string(m["x_other"]) != "1" {
					t.Errorf("the client's other Extra was lost: %s", b)
				}
				return string(m[tc.member])
			}
			want := tc.want
			if want == "" {
				want = `"client"`
			}
			if got := sent(tc.own); !strings.Contains(got, want) {
				t.Errorf("%s = %s, want %s", tc.member, got, want)
			}
			if got := sent(Options{}); got != `"client"` {
				t.Errorf("%s with nothing set = %s, want the client's", tc.member, got)
			}
			own := tc.own
			own.Extra = map[string]jsontext.Value{tc.member: jsontext.Value(`"own"`)}
			if got := sent(own); got != `"own"` {
				t.Errorf("%s with the request's own Extra = %s, want it", tc.member, got)
			}
			if len(client.Extra) != 2 {
				t.Errorf("the client's Extra was written to: %v", client.Extra)
			}
		})
	}
}

// brokenWriter fails its nth write halfway through, or its nth flush, then
// recovers, as a connection that times out once does.
type brokenWriter struct {
	buf          bytes.Buffer
	write, flush int
}

func (w *brokenWriter) Write(p []byte) (int, error) {
	if w.write--; w.write == 0 {
		n, _ := w.buf.Write(p[:len(p)/2])
		return n, io.ErrClosedPipe
	}
	return w.buf.Write(p)
}

func (w *brokenWriter) Flush() error {
	if w.flush--; w.flush == 0 {
		return io.ErrClosedPipe
	}
	return nil
}

// TestServerStreamWriteFailureEndsStream: a write or flush that fails ends
// the stream, whichever event it was for: a frame may be half written, and
// the next one would be read as part of it.
func TestServerStreamWriteFailureEndsStream(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Delta: "a"},
		{Kind: fantasy.EventKeepalive},
		{Kind: fantasy.EventTextDelta, Delta: "b"},
		{Kind: fantasy.EventPartEnd, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "ab"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	failures := 0
	for n := 1; n < 40; n++ {
		for name, w := range map[string]*brokenWriter{"write": {write: n}, "flush": {flush: n}} {
			e := NewStreamEncoder(w, EncodeOptions{})
			var err error
			for _, ev := range events {
				if err = e.Event(ev); err != nil {
					break
				}
			}
			if err == nil {
				continue // the stream has fewer than n
			}
			failures++
			if !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("%s %d: got %v, want the writer's error", name, n, err)
			}
			size := w.buf.Len()
			for _, ev := range events {
				if err := e.Event(ev); !errors.Is(err, servercodec.ErrStreamFailed) {
					t.Errorf("%s %d: %v after the failure: %v", name, n, ev.Kind, err)
				}
			}
			if err := e.Fail(io.ErrClosedPipe); !errors.Is(err, servercodec.ErrStreamFailed) {
				t.Errorf("%s %d: Fail after the failure: %v", name, n, err)
			}
			if w.buf.Len() != size {
				t.Errorf("%s %d: written after the failure: %q", name, n, w.buf.Bytes()[size:])
			}
		}
	}
	if failures < 8 {
		t.Errorf("only %d failures tried", failures)
	}
	// An explicit Flush that fails ends the stream too.
	e := NewStreamEncoder(&brokenWriter{flush: 1}, EncodeOptions{})
	if err := e.Flush(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Flush: %v", err)
	}
	if err := e.Event(events[0]); !errors.Is(err, servercodec.ErrStreamFailed) {
		t.Errorf("Event after a failed Flush: %v", err)
	}
}

// TestServerErrorForeignCodeRoundTrip: an error of another API keeps its kind
// through this package's client, as a reply and mid-stream: the foreign code
// is replaced by the one the client reads the kind from.
func TestServerErrorForeignCodeRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		kind fantasy.ErrorKind
		code string
	}{
		{fantasy.ErrOverloaded, "overloaded_error"},
		{fantasy.ErrOverloaded, "ServiceUnavailableException"},
		{fantasy.ErrRateLimit, "ThrottlingException"},
		{fantasy.ErrRateLimit, "rate_limit_error"},
		{fantasy.ErrRateLimit, "RESOURCE_EXHAUSTED"},
		{fantasy.ErrTransient, "api_error"},
		{fantasy.ErrQuota, "billing_error"},
		{fantasy.ErrContextOverflow, "ValidationException"},
		// A code of the API's own that names another kind misleads as much.
		{fantasy.ErrContextOverflow, "server_error"},
	} {
		sent := &fantasy.Error{Kind: tc.kind, Code: tc.code, Message: "m"}
		check := func(how string, m fantasy.Model) {
			t.Helper()
			var got error
			for _, err := range m.Stream(t.Context(), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}) {
				if err != nil {
					got = err
				}
			}
			fe, ok := got.(*fantasy.Error)
			if !ok || fe.Kind != tc.kind || fe.Retryable() != sent.Retryable() {
				t.Errorf("%s: %v %s: client read %v", how, tc.kind, tc.code, got)
			}
		}
		status, header, body := EncodeError(sent)
		c := New("")
		c.Transport.HTTP = &http.Client{Transport: errorReply{status, header, body}}
		check("reply", c)

		var out bytes.Buffer
		e := NewStreamEncoder(&out, EncodeOptions{})
		if err := e.Fail(sent); err != nil {
			t.Fatal(err)
		}
		check("stream", serverClient(out.Bytes(), true))
	}
}

type errorReply struct {
	status int
	header http.Header
	body   []byte
}

func (s errorReply) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: s.status, Header: s.header, Body: io.NopCloser(bytes.NewReader(s.body)), Request: r}, nil
}
