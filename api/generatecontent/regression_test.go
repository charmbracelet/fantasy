package generatecontent

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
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
	schema := jsontext.Value(`{"type":"object"}`)
	for _, tc := range []struct {
		name, member string
		own          Options
		want         string // what the member must contain; "" for the client's
	}{
		{"thinking budget", "generationConfig", Options{ThinkingBudget: new(int)}, `"thinkingBudget":0`},
		{"thinking level", "generationConfig", Options{ThinkingLevel: "LOW"}, `"LOW"`},
		{"hidden thoughts", "generationConfig", Options{HideThoughts: true}, `"thinkingConfig"`},
		{"cached content", "cachedContent", Options{CachedContent: "cachedContents/c"}, `"cachedContents/c"`},
		{"tools", "tools", Options{Tools: []Tool{{FunctionDeclarations: []FunctionDeclaration{{Name: "extra"}}}}}, `"extra"`},
		{"unrelated field", "generationConfig", Options{CachedContent: "cachedContents/c"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &fantasy.Request{
				Model: "gemini-2.5-flash", MaxTokens: 8192, Messages: []fantasy.Message{fantasy.User("hi")},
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

// TestLegacySchemaNamesAndData: a property named like a keyword is a
// property, and default, example, enum and const hold data that is not
// rewritten.
func TestLegacySchemaNamesAndData(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"properties named like keywords": {
			`{"type":"OBJECT","properties":{"type":{"type":"STRING"},"nullable":{"type":"BOOLEAN"}}}`,
			`{"type":"object","properties":{"type":{"type":"string"},"nullable":{"type":"boolean"}}}`,
		},
		"properties named like maps and data": {
			`{"type":"OBJECT","properties":{"properties":{"type":"OBJECT","nullable":true},"default":{"type":"STRING"},"exclusiveMinimum":{"type":"NUMBER","default":1}}}`,
			`{"type":"object","properties":{"properties":{"type":["object","null"]},"default":{"type":"string"},"exclusiveMinimum":{"type":"number","default":1}}}`,
		},
		"other name maps": {
			`{"$defs":{"type":{"type":"STRING"}},"definitions":{"nullable":{"type":"STRING"}},"patternProperties":{"type":{"type":"STRING"}},"dependentSchemas":{"type":{"type":"OBJECT"}}}`,
			`{"$defs":{"type":{"type":"string"}},"definitions":{"nullable":{"type":"string"}},"patternProperties":{"type":{"type":"string"}},"dependentSchemas":{"type":{"type":"object"}}}`,
		},
		"dependencies": {
			`{"dependencies":{"type":["a"],"b":{"type":"OBJECT"}},"dependentRequired":{"type":["a"]}}`,
			`{"dependencies":{"type":["a"],"b":{"type":"object"}},"dependentRequired":{"type":["a"]}}`,
		},
		"default with an unknown type": {`{"type":"OBJECT","default":{"type":"Circle"}}`, `{"type":"object","default":{"type":"Circle"}}`},
		"default like a schema":        {`{"type":"OBJECT","default":{"type":"STRING","nullable":true}}`, `{"type":"object","default":{"type":"STRING","nullable":true}}`},
		"example":                      {`{"type":"OBJECT","example":{"nullable":false,"x":1}}`, `{"type":"object","example":{"nullable":false,"x":1}}`},
		"examples, enum and const": {
			`{"examples":[{"type":"A"}],"enum":[{"nullable":true}],"const":{"type":1},"type":"OBJECT","nullable":true}`,
			`{"examples":[{"type":"A"}],"enum":[{"nullable":true}],"const":{"type":1},"type":["object","null"]}`,
		},
		"schemas in arrays": {
			`{"anyOf":[{"type":"STRING","nullable":true},{"type":"OBJECT","properties":{"type":{"type":"STRING"}}}]}`,
			`{"anyOf":[{"type":["string","null"]},{"type":"object","properties":{"type":{"type":"string"}}}]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			req, err := decodeReq([]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":` + tc.in + `}]}]}`))
			if err != nil {
				t.Fatal(err)
			}
			if got := string(req.Tools[0].Schema); got != tc.want {
				t.Errorf("\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

// TestRetryDelayIsProtobufDuration: RetryInfo.retryDelay is decimal seconds,
// with at most nine fractional digits, and the client reads it back.
func TestRetryDelayIsProtobufDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		500 * time.Millisecond:         "0.5s",
		time.Nanosecond:                "0.000000001s",
		1500 * time.Millisecond:        "1.5s",
		10 * time.Second:               "10s",
		90 * time.Second:               "90s",
		2*time.Hour + 30*time.Second:   "7230s",
		time.Duration(36_696_508_884):  "36.696508884s", // its shortest float has 15 decimals
		24*time.Hour + time.Nanosecond: "86400.000000001s",
	} {
		_, _, body := EncodeError(&fantasy.Error{Kind: fantasy.ErrRateLimit, RetryAfter: d})
		if !strings.Contains(string(body), `"retryDelay":"`+want+`"`) {
			t.Errorf("%v: %s, want %s", d, body, want)
		}
		st := parseError(body)
		if got := statusFromBody(&st).RetryAfter; got != d {
			t.Errorf("%v: client read %v", d, got)
		}
	}
}

// TestServerStreamNothingAfterCutCall: text after a tool call cut off by max
// tokens is refused, as any part is: the client takes the call for a whole
// one unless the finish follows it.
func TestServerStreamNothingAfterCutCall(t *testing.T) {
	cut := fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f", Input: jsontext.Value(`"{}"`), Invalid: true}}
	open := func(t *testing.T, w io.Writer, first string) *StreamEncoder {
		t.Helper()
		e := NewStreamEncoder(w, EncodeOptions{})
		for _, ev := range []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
			psEvent(0, fantasy.Part{Kind: fantasy.PartText}), tdEvent(0, first),
			psEvent(1, cut), pendEvent(1, cut),
		} {
			if err := e.Event(ev); err != nil {
				t.Fatal(err)
			}
		}
		return e
	}
	var out strings.Builder
	e := open(t, &out, "a")
	size := out.Len()
	if err := e.Event(tdEvent(0, "late")); fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Errorf("text after a cut call: %v", err)
	}
	if out.Len() != size {
		t.Errorf("written after a cut call: %s", out.String()[size:])
	}
	// Half a rune still held at the text's end is dropped, so the finish
	// follows the call and the client reads it as cut.
	out.Reset()
	e = open(t, &out, "a\xe2\x82")
	if err := e.Event(pendEvent(0, fantasy.TextPart("a\xe2\x82"))); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(finEvent()); err != nil {
		t.Fatal(err)
	}
	r := gather(t, serverEvents(t, out.String(), true, "m"))
	if calls := r.Message.ToolCalls(); len(calls) != 1 || !calls[0].Invalid || r.Finish != fantasy.FinishLength {
		t.Errorf("client read %+v, finish %v\n%s", calls, r.Finish, out.String())
	}
}
