package responses

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/transport"
)

func serverClient(body []byte, streamed bool) *Client {
	ctype := "application/json"
	if streamed {
		ctype = "text/event-stream"
	}
	return &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: funcRT(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ctype}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}}}
}

// serverEvents is body as the v2 client reports it, for a request of model.
func serverEvents(t *testing.T, body []byte, streamed bool, model string) []fantasy.Event {
	t.Helper()
	var out []fantasy.Event
	m := fantasytest.Check(t, API, serverClient(body, streamed))
	for ev, err := range m.Stream(t.Context(), &fantasy.Request{Model: model}) {
		if err != nil {
			t.Fatalf("client rejected the stream: %v\n%s", err, body)
		}
		out = append(out, ev)
	}
	return out
}

// gather folds events into the response they describe.
func gather(t *testing.T, events []fantasy.Event) *fantasy.Response {
	t.Helper()
	var a fantasy.Accumulator
	for _, ev := range events {
		a.Add(ev)
	}
	if !a.Finished() {
		t.Fatalf("no finish in %d events", len(events))
	}
	return a.Response()
}

// checkEvents fails unless want and got are the same stream: the same
// finish, id, usage and parts (text, reasoning with its id and encrypted
// content, tool calls with their call ids and arguments, annotations);
// strict also requires the same deltas event by event.
func checkEvents(t *testing.T, want, got []fantasy.Event, strict bool) {
	t.Helper()
	w, g := gather(t, want), gather(t, got)
	if w.Finish != g.Finish || w.Info.FinishRaw != "" && w.Info.FinishRaw != g.Info.FinishRaw || w.Info.ID != g.Info.ID || w.Usage != g.Usage {
		t.Errorf("finish/info/usage: got %v %q %q %+v, want %v %q %q %+v", g.Finish, g.Info.FinishRaw, g.Info.ID, g.Usage, w.Finish, w.Info.FinishRaw, w.Info.ID, w.Usage)
	}
	if len(w.Message.Parts) != len(g.Message.Parts) {
		t.Fatalf("parts: got %d, want %d\ngot  %+v\nwant %+v", len(g.Message.Parts), len(w.Message.Parts), g.Message.Parts, w.Message.Parts)
	}
	for i := range w.Message.Parts {
		a, b := &w.Message.Parts[i], &g.Message.Parts[i]
		if a.Kind != b.Kind || a.Text != b.Text {
			t.Errorf("part %d: got %v %q, want %v %q", i, b.Kind, b.Text, a.Kind, a.Text)
		}
		if (a.Reasoning == nil) != (b.Reasoning == nil) {
			t.Fatalf("part %d: reasoning got %+v, want %+v", i, b.Reasoning, a.Reasoning)
		}
		if a.Reasoning != nil && (a.Reasoning.Text != b.Reasoning.Text || !bytes.Equal(a.Reasoning.Encrypted, b.Reasoning.Encrypted) || !sameItemID(a.Reasoning.ID, b.Reasoning.ID, "rs_")) {
			t.Errorf("part %d reasoning: got %+v, want %+v", i, b.Reasoning, a.Reasoning)
		}
		if (a.ToolCall == nil) != (b.ToolCall == nil) {
			t.Fatalf("part %d: tool call got %+v, want %+v", i, b.ToolCall, a.ToolCall)
		}
		if a.ToolCall != nil {
			if a.ToolCall.ID != b.ToolCall.ID || !sameItemID(a.ToolCall.ItemID, b.ToolCall.ItemID, "fc_") || a.ToolCall.Name != b.ToolCall.Name || a.ToolCall.Invalid != b.ToolCall.Invalid {
				t.Errorf("part %d tool call: got %+v, want %+v", i, b.ToolCall, a.ToolCall)
			}
			sameJSON(t, string(b.ToolCall.Input), string(a.ToolCall.Input))
		}
		if (a.Provider == nil) != (b.Provider == nil) || a.Provider != nil && (a.Provider.Type != b.Provider.Type || !equalJSON(string(a.Provider.Data), string(b.Provider.Data))) {
			t.Errorf("part %d provider: got %+v, want %+v", i, b.Provider, a.Provider)
		}
		if len(a.Annotations) != len(b.Annotations) {
			t.Errorf("part %d annotations: got %d, want %d", i, len(b.Annotations), len(a.Annotations))
		}
		for j := range min(len(a.Annotations), len(b.Annotations)) {
			sameJSON(t, string(b.Annotations[j].Raw), string(a.Annotations[j].Raw))
		}
	}
	// The event kinds in order, each with its part index; deltas only when
	// strict, since a part's end may carry what its deltas did not.
	var ka, kb []string
	for _, ev := range want {
		if strict || ev.Kind != fantasy.EventTextDelta && ev.Kind != fantasy.EventReasoningDelta && ev.Kind != fantasy.EventToolInputDelta {
			ka = append(ka, fmt.Sprintf("%d:%d", ev.Index, ev.Kind))
		}
	}
	for _, ev := range got {
		if strict || ev.Kind != fantasy.EventTextDelta && ev.Kind != fantasy.EventReasoningDelta && ev.Kind != fantasy.EventToolInputDelta {
			kb = append(kb, fmt.Sprintf("%d:%d", ev.Index, ev.Kind))
		}
	}
	if strings.Join(ka, " ") != strings.Join(kb, " ") {
		t.Errorf("event sequence differs\ngot  %s\nwant %s", strings.Join(kb, " "), strings.Join(ka, " "))
		return
	}
	if !strict {
		return
	}
	for i := range want {
		a, b := want[i], got[i]
		if (a.Kind == fantasy.EventTextDelta || a.Kind == fantasy.EventReasoningDelta || a.Kind == fantasy.EventToolInputDelta) && a.Delta != b.Delta {
			t.Errorf("delta %d differs: got %q, want %q", i, b.Delta, a.Delta)
		}
	}
}

// sameItemID compares a model-side item id with the one the wire carries:
// an id the model carried must survive, and one it did not is generated by
// the encoder (every output item has an id).
func sameItemID(want, got, prefix string) bool {
	if want != "" {
		return want == got
	}
	return strings.HasPrefix(got, prefix)
}

// streamEvent feeds ev to e the way a model's stream feeds a gateway.
func streamEvent(e *StreamEncoder, ev fantasy.Event) error {
	switch ev.Kind {
	case fantasy.EventStart:
		return e.Start(*ev.Info)
	case fantasy.EventFinish:
		return e.Finish(ev)
	default:
		return e.Event(ev)
	}
}

// encodeEvents streams events through a server encoder and reads the
// result back with the client, under fantasytest's contract check.
func encodeEvents(t *testing.T, events []fantasy.Event, opts StreamOptions) (wire []byte, got []fantasy.Event) {
	t.Helper()
	var out strings.Builder
	e := NewStreamEncoder(&out, opts)
	for _, ev := range events {
		if err := streamEvent(e, ev); err != nil {
			t.Fatalf("encoding %+v: %v", ev, err)
		}
	}
	wire = []byte(out.String())
	if e.state == servercodec.Failed {
		return wire, serverEvents(t, wire, true, opts.Model)
	}
	model := opts.Model
	for _, ev := range events {
		if ev.Kind == fantasy.EventStart && ev.Info != nil {
			model = ev.Info.Model
		}
	}
	return wire, serverEvents(t, wire, true, model)
}

// wireEvents lists the event names of an SSE body, in order.
func wireEvents(t *testing.T, wire []byte) []string {
	t.Helper()
	var names []string
	for _, line := range strings.Split(string(wire), "\n") {
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		t.Fatalf("no events in %q", wire)
	}
	return names
}

// encodeWire is the JSON the client sends for req.
func encodeWire(t *testing.T, req *fantasy.Request) []byte {
	t.Helper()
	wire, err := NewRequest(req, nil)
	if err != nil {
		t.Fatalf("accepted request does not re-encode: %v\nrequest %+v", err, req)
	}
	b, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("wire encoding failed: %v", err)
	}
	return b
}

// equalJSON reports whether two raw JSON values mean the same.
func equalJSON(a, b string) bool {
	return len(cassette.BodyDiff([]byte(a), []byte(b))) == 0
}
