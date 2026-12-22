package generatecontent

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

type r4Reply string

func (body r4Reply) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
}

type r4Typed struct{ ctype, body string }

func (c r4Typed) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {c.ctype}}, Body: io.NopCloser(strings.NewReader(c.body)), Request: r}, nil
}

// TestRawJSONErrorAsEventStream: an error body labelled text/event-stream
// without SSE framing is the error, not an empty stream.
func TestRawJSONErrorAsEventStream(t *testing.T) {
	for _, body := range []string{
		`{"error":{"code":429,"message":"slow down","status":"RESOURCE_EXHAUSTED"}}`,
		"\n" + `[{"error":{"code":429,"message":"slow down","status":"RESOURCE_EXHAUSTED"}}]`,
		`{"error":{"code":429,"message":"slow down"}}`,
	} {
		c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: r4Reply(body)}}}
		_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}})
		fe, ok := err.(*fantasy.Error)
		if !ok || fe.Kind != fantasy.ErrRateLimit || fe.Message != "slow down" {
			t.Errorf("%q: %v", body, err)
		}
	}
}

// TestForeignReply: a 200 whose JSON is some gateway's error, not a
// Response, fails for good; it used to be retried as a stream cut short.
func TestForeignReply(t *testing.T) {
	generate := func(ctype, body string) (*fantasy.Response, error) {
		c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: r4Typed{ctype, body}}}}
		return fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}})
	}
	for body, message := range map[string]string{
		`{"message":"Unauthorized"}`:                 "Unauthorized",
		`{"detail":"Unauthorized"}`:                  "Unauthorized",
		`[{"message":"Unauthorized"}]`:               "Unauthorized",
		`{"message":"Unauth\u006frized","x":[1]}`:    "Unauthorized",
		`{"detail":[{"msg":"field required"}]}`:      `{"detail":[{"msg":"field required"}]}`,
		`{"candidates":[],"message":{"not":"text"}}`: `{"candidates":[],"message":{"not":"text"}}`,
	} {
		for _, ctype := range []string{"application/json", "text/event-stream"} {
			_, err := generate(ctype, body)
			fe, ok := err.(*fantasy.Error)
			if !ok || fe.Message != message || fe.Kind != fantasy.ErrUnknown || fe.Retryable() || string(fe.Body) != body {
				t.Errorf("%s as %s: %v, want message %q", body, ctype, err, message)
			}
		}
	}
	// A numeric code is the HTTP status it stands for.
	if _, err := generate("application/json", `{"code":401,"message":"no"}`); fantasy.KindOf(err) != fantasy.ErrAuth {
		t.Errorf("code 401: %v", err)
	}
	// The API's own envelopes are read as before.
	if _, err := generate("application/json", `{"promptFeedback":{"blockReason":"SAFETY"}}`); fantasy.KindOf(err) != fantasy.ErrContentFilter {
		t.Errorf("blocked: %v", err)
	}
	if _, err := generate("application/json", `{"responseId":"r","message":"note"}`); fantasy.KindOf(err) != fantasy.ErrTransient {
		t.Errorf("cut short: %v", err)
	}
	if _, err := generate("application/json", `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"message":"note"}`); err != nil {
		t.Errorf("reply: %v", err)
	}
}
