package generatecontent

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
)

// serverClient is a client whose transport answers 200 with body, framed
// as an event stream or as one JSON reply.
func serverClient(t *testing.T, body string, streamed bool) fantasy.Model {
	t.Helper()
	ctype := "application/json"
	if streamed {
		ctype = "text/event-stream"
	}
	return client(t, &server{ctype: ctype, body: body})
}

// serverEvents is body as the package's client reports it, for a request
// of model: the expectation of every re-encoding test, read by the client
// from the recorded bytes, never by the code under test.
func serverEvents(t *testing.T, body string, streamed bool, model string) []fantasy.Event {
	t.Helper()
	var out []fantasy.Event
	for ev, err := range serverClient(t, body, streamed).Stream(t.Context(), &fantasy.Request{Model: model}) {
		if err != nil {
			t.Fatalf("client rejected the reply: %v\n%s", err, body)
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

// checkEvents fails unless want and got describe the same reply: the same
// finish, raw finish reason (a finish that names none reads back as the
// API's name for it), finish message, id, model, usage and parts (text,
// reasoning with its text, signature and producer, files, tool calls with
// their ids and arguments, provider parts), and the same event kinds in
// order. Deltas are not counted one by one: the wire may carry a split
// rune from one delta into the next, and the parts hold the text anyway.
func checkEvents(t *testing.T, want, got []fantasy.Event) {
	t.Helper()
	w, g := gather(t, want), gather(t, got)
	if w.Finish != g.Finish || w.Info.FinishRaw != "" && w.Info.FinishRaw != g.Info.FinishRaw || w.Info.FinishMessage != g.Info.FinishMessage ||
		w.Info.ID != g.Info.ID || w.Info.Model != g.Info.Model || w.Usage != g.Usage {
		t.Errorf("finish/info/usage: got %v %q %q %q %q %+v, want %v %q %q %q %q %+v", g.Finish, g.Info.FinishRaw, g.Info.FinishMessage, g.Info.ID, g.Info.Model, g.Usage,
			w.Finish, w.Info.FinishRaw, w.Info.FinishMessage, w.Info.ID, w.Info.Model, w.Usage)
	}
	if len(w.Message.Parts) != len(g.Message.Parts) {
		t.Fatalf("parts: got %d, want %d\ngot  %+v\nwant %+v", len(g.Message.Parts), len(w.Message.Parts), g.Message.Parts, w.Message.Parts)
	}
	for i := range w.Message.Parts {
		a, b := &w.Message.Parts[i], &g.Message.Parts[i]
		if a.Kind != b.Kind || a.Text != b.Text {
			t.Errorf("part %d: got %v %q, want %v %q", i, b.Kind, b.Text, a.Kind, a.Text)
			continue
		}
		if (a.Reasoning == nil) != (b.Reasoning == nil) {
			t.Errorf("part %d: reasoning got %+v, want %+v", i, b.Reasoning, a.Reasoning)
		} else if a.Reasoning != nil && (a.Reasoning.Text != b.Reasoning.Text || string(a.Reasoning.Signature) != string(b.Reasoning.Signature) || a.Reasoning.Producer != b.Reasoning.Producer) {
			t.Errorf("part %d reasoning: got %+v, want %+v", i, b.Reasoning, a.Reasoning)
		}
		if (a.File == nil) != (b.File == nil) || a.File != nil && (a.File.MediaType != b.File.MediaType || a.File.URL != b.File.URL || string(a.File.Data) != string(b.File.Data)) {
			t.Errorf("part %d file: got %+v, want %+v", i, b.File, a.File)
		}
		if (a.ToolCall == nil) != (b.ToolCall == nil) {
			t.Errorf("part %d: tool call got %+v, want %+v", i, b.ToolCall, a.ToolCall)
		} else if a.ToolCall != nil {
			if a.ToolCall.ID != b.ToolCall.ID || a.ToolCall.ItemID != b.ToolCall.ItemID || a.ToolCall.Name != b.ToolCall.Name || a.ToolCall.Invalid != b.ToolCall.Invalid {
				t.Errorf("part %d tool call: got %+v, want %+v", i, b.ToolCall, a.ToolCall)
			}
			if !equalJSON(string(b.ToolCall.Input), string(a.ToolCall.Input)) {
				t.Errorf("part %d arguments: got %s, want %s", i, b.ToolCall.Input, a.ToolCall.Input)
			}
		}
		if (a.Provider == nil) != (b.Provider == nil) || a.Provider != nil && (a.Provider.Type != b.Provider.Type || !equalJSON(string(a.Provider.Data), string(a.Provider.Data))) {
			t.Errorf("part %d provider: got %+v, want %+v", i, b.Provider, a.Provider)
		}
	}
	var ka, kb []string
	kinds := func(events []fantasy.Event) []string {
		var out []string
		for _, ev := range events {
			if ev.Kind != fantasy.EventTextDelta && ev.Kind != fantasy.EventReasoningDelta && ev.Kind != fantasy.EventToolInputDelta {
				out = append(out, fmt.Sprintf("%d:%d", ev.Index, ev.Kind))
			}
		}
		return out
	}
	ka, kb = kinds(want), kinds(got)
	if strings.Join(ka, " ") != strings.Join(kb, " ") {
		t.Errorf("event sequence differs\ngot  %s\nwant %s", strings.Join(kb, " "), strings.Join(ka, " "))
	}
}

// equalJSON reports whether two raw JSON values mean the same.
func equalJSON(a, b string) bool {
	return len(cassette.BodyDiff([]byte(a), []byte(b))) == 0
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
// result back with the client.
func encodeEvents(t *testing.T, events []fantasy.Event, opts StreamOptions) (wire string, got []fantasy.Event) {
	t.Helper()
	var out strings.Builder
	e := NewStreamEncoder(&out, opts)
	for _, ev := range events {
		if err := streamEvent(e, ev); err != nil {
			t.Fatalf("encoding %+v: %v", ev, err)
		}
	}
	wire = out.String()
	model := opts.Model
	for _, ev := range events {
		if ev.Kind == fantasy.EventStart && ev.Info != nil {
			model = ev.Info.Model
		}
	}
	return wire, serverEvents(t, wire, opts.AltSSE, model)
}

// encodeWire is the JSON the client sends for req.
func encodeWire(t *testing.T, req *fantasy.Request) []byte {
	t.Helper()
	wire, err := NewRequest(req, nil)
	if err != nil {
		t.Fatalf("accepted request does not re-encode: %v\nrequest %+v", err, req)
	}
	body, release, err := encode(wire, nil)
	if err != nil {
		t.Fatalf("wire encoding failed: %v", err)
	}
	defer release()
	return append([]byte(nil), body...)
}

// producerOf is the Producer of reasoning and provider parts decoded from
// a request, whose model is in the URL path and not in the body.
var producerOf = fantasy.ProducerOf(API, "")
