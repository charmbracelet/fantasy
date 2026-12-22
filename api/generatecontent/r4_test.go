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
