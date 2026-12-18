//go:build !race

package bedrock

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/transport"
)

// TestAllocBudget enforces the per-delta allocation budget on the long
// recorded streams with eventstream framing, through the whole client
// (one request per run, so the fixed cost of a call is included).
func TestAllocBudget(t *testing.T) {
	for _, api := range []string{benchfixture.Converse, benchfixture.Invoke} {
		spec := benchfixture.Long(api)
		rt := &replayBody{body: spec.Body()}
		var m fantasy.Model
		if api == benchfixture.Converse {
			m = &converse.Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: rt.client()}, Adapter: ConverseAdapter()}
		} else {
			m = &messages.Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: rt.client()}, Adapter: MessagesAdapter()}
		}
		req := &fantasy.Request{Model: "m", MaxTokens: 10, Messages: []fantasy.Message{fantasy.User("hi")}}
		got := benchfixture.AllocsPerDelta(5, spec.Deltas(), func() {
			for _, err := range m.Stream(t.Context(), req) {
				if err != nil {
					t.Fatal(err)
				}
			}
		})
		t.Logf("%s: %.3f allocs/delta over %d deltas", api, got, spec.Deltas())
		if got > benchfixture.DeltaAllocBudget {
			t.Errorf("%s: %.3f allocs/delta, budget %.0f", api, got, benchfixture.DeltaAllocBudget)
		}
	}
}

type replayBody struct{ body []byte }

func (r *replayBody) client() *http.Client { return &http.Client{Transport: r} }

func (r *replayBody) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Body.Close()
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}},
		Body: io.NopCloser(bytes.NewReader(r.body)), Request: req}, nil
}
