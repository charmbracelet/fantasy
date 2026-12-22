package converse

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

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
		{"additional fields", "additionalModelRequestFields", Options{AdditionalModelRequestFields: map[string]jsontext.Value{"k": jsontext.Value("7")}}, `"k":7`},
		{"no field", "additionalModelRequestFields", Options{}, ""},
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
