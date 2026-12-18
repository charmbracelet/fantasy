//go:build !race

package agent

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/transport"
)

type replayBody []byte

func (b replayBody) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Body.Close()
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
}

// TestAllocBudget measures a whole agent step over the long recorded
// chat-completions stream (HTTP, parse, Accumulate, agent events), with
// the reply's tool calls left pending. Forwarding boxes each delta into an
// Event, one allocation; parse plus forwarding must stay within the
// per-delta budget.
func TestAllocBudget(t *testing.T) {
	spec := benchfixture.Long(benchfixture.ChatCompletions)
	m := &chatcompletions.Client{Transport: transport.Client{BaseURL: "http://fake", HTTP: &http.Client{Transport: replayBody(spec.Body())}}}
	a := &Agent{Model: m, Tools: []Tool{{Name: "write", Schema: []byte(benchfixture.ToolByName("write").Schema)}}}
	got := benchfixture.AllocsPerDelta(3, spec.Deltas(), func() {
		s := &State{Messages: []fantasy.Message{fantasy.User("go")}}
		for _, err := range a.Run(t.Context(), s) {
			if err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Logf("%.3f allocs/delta over %d deltas", got, spec.Deltas())
	if got > benchfixture.DeltaAllocBudget {
		t.Errorf("%.3f allocs/delta, budget %.0f", got, benchfixture.DeltaAllocBudget)
	}
}
