package converse

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/internal/eventstream"
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// bodyRT answers every request with body and the given content type.
type bodyRT struct {
	body  []byte
	ctype string
	hdr   http.Header
}

func (r bodyRT) RoundTrip(req *http.Request) (*http.Response, error) {
	io.Copy(io.Discard, req.Body)
	req.Body.Close()
	h := http.Header{"Content-Type": {r.ctype}}
	for k, v := range r.hdr {
		h[k] = v
	}
	return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(r.body)), Request: req}, nil
}

// streamEvent is one eventstream message an encoder wrote: Type is its
// :event-type, or its :exception-type for an exception.
type streamEvent struct {
	Type      string
	Exception bool
	Payload   []byte
}

// readFrames decodes the messages in wire, checking the headers every one
// must have.
func readFrames(wire []byte) []streamEvent {
	var out []streamEvent
	r := eventstream.Reader{R: bytes.NewReader(wire)}
	for r.Next() {
		se := streamEvent{Type: string(r.Header(":event-type")), Payload: bytes.Clone(r.Payload)}
		switch typ := string(r.Header(":message-type")); {
		case typ == "exception":
			se.Type, se.Exception = string(r.Header(":exception-type")), true
		case typ != "event":
			panic("message type " + typ)
		}
		if string(r.Header(":content-type")) != "application/json" || se.Type == "" {
			panic(fmt.Sprintf("message headers %q", r.Headers))
		}
		out = append(out, se)
	}
	if r.Err != io.EOF {
		panic(r.Err)
	}
	return out
}

// testEncoder is a StreamEncoder whose calls return the events they wrote.
type testEncoder struct {
	e   *StreamEncoder
	out *bytes.Buffer
}

func newTestEncoder() testEncoder {
	var out bytes.Buffer
	return testEncoder{NewStreamEncoder(&out, EncodeOptions{}), &out}
}

func (e testEncoder) written() []streamEvent {
	defer e.out.Reset()
	return readFrames(e.out.Bytes())
}

func (e testEncoder) Event(ev fantasy.Event) ([]streamEvent, error) {
	err := e.e.Event(ev)
	return e.written(), err
}

func (e testEncoder) Fail(cause error) (se streamEvent, err error) {
	err = e.e.Fail(cause)
	if w := e.written(); len(w) == 1 {
		se = w[0]
	}
	return se, err
}

// encodeEvents returns the events e writes for events.
func encodeEvents(t *testing.T, e testEncoder, events []fantasy.Event) []streamEvent {
	t.Helper()
	var out []streamEvent
	for _, ev := range events {
		ps, err := e.Event(ev)
		if err != nil {
			t.Fatalf("encoding %v: %v", ev.Kind, err)
		}
		out = append(out, ps...)
	}
	return out
}

// payloadJSON is the JSON of labelled events, for tests that compare bytes.
func payloadJSON(events []streamEvent) [][]byte {
	out := make([][]byte, len(events))
	for i, e := range events {
		out[i] = e.Payload
	}
	return out
}

// streamModel answers a request with labelled events as ConverseStream
// events.
func streamModel(events []streamEvent) *Client {
	evs := make([]ev, len(events))
	for i, e := range events {
		evs[i] = ev{e.Type, string(e.Payload)}
	}
	src := &source{evs: evs}
	return &Client{
		Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: payloadRT{}}},
		Adapter:   Adapter{Events: func(*http.Response) sse.Source { return src }},
	}
}

type payloadRT struct{}

func (payloadRT) RoundTrip(req *http.Request) (*http.Response, error) {
	io.Copy(io.Discard, req.Body)
	req.Body.Close()
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}, "X-Amzn-Requestid": {"rid"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

// readBack feeds labelled events through the client and returns the events,
// failing on an unexpected error.
func readBack(t *testing.T, events []streamEvent, model string) []fantasy.Event {
	t.Helper()
	evs, err := readStream(t, streamModel(events), model)
	if err != nil {
		t.Fatalf("client rejected the stream: %v", err)
	}
	return evs
}

func readStream(t *testing.T, m fantasy.Model, model string) ([]fantasy.Event, error) {
	t.Helper()
	var out []fantasy.Event
	var got error
	for ev, err := range fantasytest.Check(t, API, m).Stream(t.Context(), &fantasy.Request{Model: model, MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if err != nil {
			got = err
			break
		}
		out = append(out, ev)
	}
	return out, got
}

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

// checkStreamEvents compares the meaningful stream: event kinds and delta
// text (usage folded), and the collected response.
func checkStreamEvents(t *testing.T, want, got []fantasy.Event) {
	t.Helper()
	w, g := gather(t, want), gather(t, got)
	if w.Finish != g.Finish || w.Usage != g.Usage || w.Info.ID != g.Info.ID && w.Info.ID != "" || w.Info.FinishRaw != "" && w.Info.FinishRaw != g.Info.FinishRaw {
		t.Errorf("finish/info/usage: got %v %q %+v, want %v %q %+v", g.Finish, g.Info.FinishRaw, g.Usage, w.Finish, w.Info.FinishRaw, w.Usage)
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
			t.Errorf("part %d reasoning: got %+v, want %+v", i, b.Reasoning, a.Reasoning)
		} else if a.Reasoning != nil && (a.Reasoning.Text != b.Reasoning.Text || !bytes.Equal(a.Reasoning.Signature, b.Reasoning.Signature) || !bytes.Equal(a.Reasoning.Encrypted, b.Reasoning.Encrypted) || a.Reasoning.Producer != b.Reasoning.Producer) {
			t.Errorf("part %d reasoning: got %+v, want %+v", i, b.Reasoning, a.Reasoning)
		}
		if (a.ToolCall == nil) != (b.ToolCall == nil) {
			t.Errorf("part %d tool call: got %+v, want %+v", i, b.ToolCall, a.ToolCall)
		} else if a.ToolCall != nil && (a.ToolCall.ID != "" && a.ToolCall.ID != b.ToolCall.ID || a.ToolCall.Name != b.ToolCall.Name || !bytes.Equal(a.ToolCall.Input, b.ToolCall.Input) || a.ToolCall.Invalid != b.ToolCall.Invalid) {
			t.Errorf("part %d tool call: got %+v, want %+v", i, b.ToolCall, a.ToolCall)
		}
	}
	// Event kinds and deltas, usage events excluded (the encoder folds them
	// into metadata).
	filter := func(evs []fantasy.Event) []fantasy.Event {
		var out []fantasy.Event
		for _, ev := range evs {
			if ev.Kind != fantasy.EventUsage && ev.Kind != fantasy.EventKeepalive {
				out = append(out, ev)
			}
		}
		return out
	}
	we, ge := filter(want), filter(got)
	if len(we) != len(ge) {
		t.Fatalf("events: got %d, want %d\ngot  %+v\nwant %+v", len(ge), len(we), ge, we)
	}
	for i := range we {
		a, b := we[i], ge[i]
		if a.Kind != b.Kind || a.Index != b.Index || a.Delta != b.Delta {
			t.Errorf("event %d: got %v[%d] %q, want %v[%d] %q", i, b.Kind, b.Index, b.Delta, a.Kind, a.Index, a.Delta)
		}
	}
}

func TestServerStreamTextAndUsage(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "rid", Model: "m"}},
		{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 110, CacheReadTokens: 100}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "Hel"},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "lo"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "Hello"}},
		{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{OutputTokens: 2}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	e := newTestEncoder()
	payloads := encodeEvents(t, e, events)
	if len(payloads) != 6 {
		t.Fatalf("got %d payloads: %q", len(payloads), payloadJSON(payloads))
	}
	want := []string{
		`{"role":"assistant"}`,
		`{"contentBlockIndex":0,"delta":{"text":"Hel"}}`,
		`{"contentBlockIndex":0,"delta":{"text":"lo"}}`,
		`{"contentBlockIndex":0}`,
		`{"stopReason":"end_turn"}`,
		`{"usage":{"inputTokens":10,"outputTokens":2,"totalTokens":112,"cacheReadInputTokens":100}}`,
	}
	wantTypes := []string{EventMessageStart, EventContentBlockDelta, EventContentBlockDelta, EventContentBlockStop, EventMessageStop, EventMetadata}
	for i, w := range want {
		if string(payloads[i].Payload) != w || payloads[i].Type != wantTypes[i] {
			t.Errorf("event %d: got %s %s, want %s %s", i, payloads[i].Type, payloads[i].Payload, wantTypes[i], w)
		}
	}
	checkStreamEvents(t, events, readBack(t, payloads, "m"))
}

func TestServerStreamReasoningAndParallelTools(t *testing.T) {
	producer := fantasy.ProducerOf(API, "m")
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "rid", Model: "m"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{}}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "let me "},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "think"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "let me think", Signature: []byte("c2ln"), Producer: producer}}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Encrypted: []byte{1, 2, 3}, Producer: producer}}},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "tooluse_a", Name: "get_weather"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"city":`},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `"Paris"}`},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "tooluse_a", Name: "get_weather", Input: []byte(`{"city":"Paris"}`)}}},
		{Kind: fantasy.EventPartStart, Index: 3, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{Name: "get_time"}}},
		{Kind: fantasy.EventPartEnd, Index: 3, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{Name: "get_time", Input: []byte(`{}`)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	e := newTestEncoder()
	payloads := encodeEvents(t, e, events)
	all := string(bytes.Join(payloadJSON(payloads), []byte("\n")))
	for _, want := range []string{
		`{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"let me "}}}`,
		`{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"think"}}}`,
		`{"contentBlockIndex":0,"delta":{"reasoningContent":{"signature":"c2ln"}}}`,
		`{"contentBlockIndex":1,"delta":{"reasoningContent":{"redactedContent":"AQID"}}}`,
		`{"contentBlockIndex":2,"start":{"toolUse":{"toolUseId":"tooluse_a","name":"get_weather"}}}`,
		`{"contentBlockIndex":2,"delta":{"toolUse":{"input":"{\"city\":"}}}`,
		`{"contentBlockIndex":2,"delta":{"toolUse":{"input":"\"Paris\"}"}}}`,
		`{"contentBlockIndex":3,"start":{"toolUse":{"toolUseId":"tooluse_`,
		`"name":"get_time"}}`,
		`{"stopReason":"tool_use"}`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("payloads lack %s:\n%s", want, all)
		}
	}
	got := readBack(t, payloads, "m")
	checkStreamEvents(t, events, got)
	// The generated toolUseId survived and is distinct.
	parts := gather(t, got).Message.Parts
	if parts[2].ToolCall.ID != "tooluse_a" || parts[3].ToolCall.ID == "" || parts[3].ToolCall.ID == "tooluse_a" {
		t.Errorf("tool ids: %q %q", parts[2].ToolCall.ID, parts[3].ToolCall.ID)
	}
}

func TestServerStreamInvalidToolCall(t *testing.T) {
	partial := `{"text":"every number`
	input := []byte(fmt.Sprintf("%q", partial))
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "rid", Model: "m"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "tooluse_cut", Name: "save"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: partial},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "tooluse_cut", Name: "save", Input: input, Invalid: true}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls}, // a cut call forces max_tokens
	}
	e := newTestEncoder()
	payloads := encodeEvents(t, e, events)
	all := string(bytes.Join(payloadJSON(payloads), []byte("\n")))
	if strings.Count(all, `"toolUse":{"input"`) != 1 || !strings.Contains(all, `"stopReason":"max_tokens"`) || strings.Contains(all, `"contentBlockIndex":0}`) {
		t.Errorf("cut call payloads:\n%s", all)
	}
	got := readBack(t, payloads, "m")
	call := gather(t, got).Message.ToolCalls()[0]
	if !call.Invalid || call.ID != "tooluse_cut" || string(call.Input) != fmt.Sprintf("%q", partial) {
		t.Errorf("cut call did not survive: %+v", call)
	}
	if f := gather(t, got).Finish; f != fantasy.FinishLength {
		t.Errorf("finish %v, want length", f)
	}
}

func TestServerStreamSplitUTF8(t *testing.T) {
	const emoji = "😀"
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "a" + emoji[:1]},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: emoji[1:] + "b"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "a" + emoji + "b"}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `{"emoji":"` + emoji[:1]},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: emoji[1:] + `"}`},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f", Input: []byte(`{"emoji":"` + emoji + `"}`)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	e := newTestEncoder()
	payloads := encodeEvents(t, e, events)
	all := string(bytes.Join(payloadJSON(payloads), []byte("\n")))
	if strings.Contains(all, "\uFFFD") || strings.Contains(all, `\ufffd`) {
		t.Errorf("a split rune was replaced:\n%s", all)
	}
	if !strings.Contains(all, `"text":"😀b"`) || !strings.Contains(all, `"input":"😀\"}"`) {
		t.Errorf("runes not carried:\n%s", all)
	}
	checkParts(t, events, readBack(t, payloads, "m"))
	// A rune completed by the part's end is not duplicated.
	evs := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x" + emoji[:2]},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "x" + emoji}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	e = newTestEncoder()
	payloads = encodeEvents(t, e, evs)
	got := readBack(t, payloads, "m")
	if txt := gather(t, got).Text(); txt != "x"+emoji {
		t.Errorf("text %q, want %q", txt, "x"+emoji)
	}
}

// TestServerStreamInterleavedSplitUTF8: two parts stream at once, each
// with a rune cut across two of its deltas. Each block carries its own
// tail, so the interleaving completes both runes: one part's held bytes are
// neither clobbered nor flushed as U+FFFD by the other part's delta.
func TestServerStreamInterleavedSplitUTF8(t *testing.T) {
	const emoji = "😀" // F0 9F 98 80
	const euro = "€"  // E2 82 AC
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "rid", Model: "m"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f"}}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: `{"v":"x` + emoji[:2]},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: "y" + euro[:1]},
		{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: emoji[2:] + `"}`},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: euro[1:]},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f", Input: []byte(`{"v":"x` + emoji + `"}`)}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "y" + euro}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	e := newTestEncoder()
	payloads := encodeEvents(t, e, events)
	all := string(bytes.Join(payloadJSON(payloads), []byte("\n")))
	if strings.Contains(all, "\uFFFD") || strings.Contains(all, `\ufffd`) {
		t.Errorf("an interleaved split rune was replaced:\n%s", all)
	}
	got := readBack(t, payloads, "m")
	checkParts(t, events, got)
	g := gather(t, got)
	if txt := g.Text(); txt != "y"+euro {
		t.Errorf("text %q, want %q", txt, "y"+euro)
	}
	if calls := g.Message.ToolCalls(); len(calls) != 1 || string(calls[0].Input) != `{"v":"x`+emoji+`"}` {
		t.Errorf("calls %+v", calls)
	}
}

// checkParts compares the collected response only, for streams whose delta
// boundaries may differ (a carried rune changes them).
func checkParts(t *testing.T, want, got []fantasy.Event) {
	t.Helper()
	w, g := gather(t, want), gather(t, got)
	if w.Finish != g.Finish || w.Usage != g.Usage || len(w.Message.Parts) != len(g.Message.Parts) {
		t.Fatalf("response: got %+v, want %+v", g, w)
	}
	for i := range w.Message.Parts {
		a, b := &w.Message.Parts[i], &g.Message.Parts[i]
		if a.Kind != b.Kind || a.Text != b.Text || (a.Reasoning == nil) != (b.Reasoning == nil) || a.Reasoning != nil && (a.Reasoning.Text != b.Reasoning.Text || !bytes.Equal(a.Reasoning.Signature, b.Reasoning.Signature)) {
			t.Errorf("part %d: got %+v, want %+v", i, b, a)
		}
		if (a.ToolCall == nil) != (b.ToolCall == nil) || a.ToolCall != nil && (a.ToolCall.ID != "" && a.ToolCall.ID != b.ToolCall.ID || a.ToolCall.Name != b.ToolCall.Name || !bytes.Equal(a.ToolCall.Input, b.ToolCall.Input)) {
			t.Errorf("part %d call: got %+v, want %+v", i, b.ToolCall, a.ToolCall)
		}
	}
}

func TestServerStreamEmptyProviderAndBadEvents(t *testing.T) {
	producer := fantasy.ProducerOf(API, "m")
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: "x", Data: []byte(`{"a":1}`)}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: "x", Data: []byte(`{"a":1}`)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	e := newTestEncoder()
	payloads := encodeEvents(t, e, events)
	if got := len(payloads); got != 3 { // messageStart, messageStop, metadata
		t.Errorf("empty/provider stream wrote %d payloads: %q", got, payloadJSON(payloads))
	}
	if g := gather(t, readBack(t, payloads, "m")); len(g.Message.Parts) != 0 || g.Finish != fantasy.FinishStop {
		t.Errorf("empty/provider stream: %+v", g)
	}
	// A provider part ending without its Provider is an invalid event.
	e = newTestEncoder()
	if _, err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider}}); err != nil {
		t.Fatal(err)
	}
	_, err := e.Event(fantasy.Event{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider}})
	if fe, ok := err.(*fantasy.Error); err == nil || !ok || fe.Kind != fantasy.ErrInvalidRequest {
		t.Errorf("provider without Provider: %v", err)
	}
	for name, ev := range map[string]fantasy.Event{
		"start without info": {Kind: fantasy.EventStart},
		"delta before part":  {Kind: fantasy.EventTextDelta, Index: 1, Delta: "x"},
		"end before part":    {Kind: fantasy.EventPartEnd, Index: 0},
		"tool without call":  {Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall}},
	} {
		e := newTestEncoder()
		_, err := e.Event(ev)
		if fe, ok := err.(*fantasy.Error); err == nil || !ok || fe.Kind != fantasy.ErrInvalidRequest {
			t.Errorf("%s: got %v, want ErrInvalidRequest", name, err)
		}
	}
}

func TestServerStreamFailAndSticky(t *testing.T) {
	e := newTestEncoder()
	var payloads []streamEvent
	for _, ev := range []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "partial"},
	} {
		ps, err := e.Event(ev)
		if err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, ps...)
	}
	failPayload, err := e.Fail(&fantasy.Error{Kind: fantasy.ErrRateLimit, Message: "Too many requests"})
	if err != nil {
		t.Fatal(err)
	}
	if string(failPayload.Payload) != `{"message":"rate limit error","__type":"ThrottlingException"}` || failPayload.Type != "throttlingException" || !failPayload.Exception {
		t.Errorf("fail event %s %s", failPayload.Type, failPayload.Payload)
	}
	// Failed is sticky.
	for _, call := range []func() error{
		func() error {
			_, err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}})
			return err
		},
		func() error {
			_, err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"})
			return err
		},
		func() error { _, err := e.Event(fantasy.Event{Kind: fantasy.EventFinish}); return err },
		func() error { _, err := e.Fail(errors.New("again")); return err },
	} {
		if err := call(); err == nil {
			t.Error("call after Fail succeeded")
		}
	}
	// The client sees the error when the adapter reports it.
	var prefix []ev
	for _, p := range payloads {
		prefix = append(prefix, ev{p.Type, string(p.Payload)})
	}
	src := &source{evs: prefix, err: &fantasy.Error{Kind: fantasy.ErrRateLimit, API: API, Code: "ThrottlingException", Message: "Too many requests"}}
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: payloadRT{}}}, Adapter: Adapter{Events: func(*http.Response) sse.Source { return src }}}
	_, err = readStream(t, c, "m")
	if fantasy.KindOf(err) != fantasy.ErrRateLimit || err == nil {
		t.Errorf("client error: %v", err)
	}

	// Finished is sticky too.
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	e = newTestEncoder()
	if _, err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Event(events[1]); err != nil {
		t.Fatal(err)
	}
	for _, call := range []func() error{
		func() error {
			_, err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}})
			return err
		},
		func() error {
			_, err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"})
			return err
		},
		func() error { _, err := e.Event(fantasy.Event{Kind: fantasy.EventFinish}); return err },
		func() error { _, err := e.Fail(errors.New("again")); return err },
	} {
		if err := call(); err == nil {
			t.Error("call after Finish succeeded")
		}
	}
}

// TestServerStreamMetadataUsageOnly: metadata carries the usage and nothing
// the upstream reported beside it, such as a guardrail trace.
func TestServerStreamMetadataUsageOnly(t *testing.T) {
	info := &fantasy.ResponseInfo{Extra: map[string]jsontext.Value{"trace": jsontext.Value(`{"promptRouter":{"name":"r"}}`)}}
	ps, err := newTestEncoder().Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop, Info: info})
	if err != nil {
		t.Fatal(err)
	}
	if meta := string(ps[len(ps)-1].Payload); meta != `{"usage":{"inputTokens":0,"outputTokens":0,"totalTokens":0}}` {
		t.Errorf("metadata %s", meta)
	}
}

func TestEncodeResponse(t *testing.T) {
	producer := fantasy.ProducerOf(API, "m")
	resp := &fantasy.Response{
		Finish: fantasy.FinishToolCalls,
		Usage:  fantasy.Usage{InputTokens: 100, CacheReadTokens: 60, CacheWriteTokens: 20, OutputTokens: 7},
		Info:   fantasy.ResponseInfo{Model: "m"},
		Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			fantasy.TextPart("hi "),
			fantasy.TextPart(""),
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "think", Signature: []byte("sig"), Producer: producer}},
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Encrypted: []byte{1, 2, 3}, Producer: producer}},
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "unsigned", Producer: producer}},
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "foreign", Signature: []byte("x"), Producer: fantasy.ProducerOf("other", "m")}},
			{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: "x", Data: []byte(`{"a":1}`)}},
			fantasy.ToolCallPart(fantasy.ToolCall{ID: "tooluse_1", Name: "f", Input: []byte(`{"a":1}`)}),
		}},
	}
	body, err := EncodeResponse(resp, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	all := string(body)
	for _, want := range []string{
		`"role":"assistant"`,
		`{"text":"hi "}`,
		`{"reasoningContent":{"reasoningText":{"text":"think","signature":"sig"}}}`,
		`{"reasoningContent":{"redactedContent":"AQID"}}`,
		`{"toolUse":{"toolUseId":"tooluse_1","name":"f","input":{"a":1}}}`,
		`"stopReason":"tool_use"`,
		`"inputTokens":20,"outputTokens":7,"totalTokens":107,"cacheReadInputTokens":60,"cacheWriteInputTokens":20`,
	} {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
	for _, absent := range []string{"unsigned", "foreign", `"x":1`} {
		if strings.Contains(all, absent) {
			t.Errorf("body copied a part it should skip (%q): %s", absent, body)
		}
	}
	// The v2 client reads the reply back into the same response.
	got := readJSON(t, body, "m")
	g := got
	// Compare parts that were written.
	if len(g.Message.Parts) != 4 || g.Usage != resp.Usage || g.Finish != fantasy.FinishToolCalls || g.Info.FinishRaw != "tool_use" {
		t.Fatalf("read back: %+v", g)
	}
	if g.Message.Parts[0].Text != "hi " || string(g.Message.Parts[1].Reasoning.Signature) != "sig" || !bytes.Equal(g.Message.Parts[2].Reasoning.Encrypted, []byte{1, 2, 3}) || g.Message.Parts[3].ToolCall.ID != "tooluse_1" {
		t.Fatalf("parts: %+v", g.Message.Parts)
	}
	// Empty response: content [] and zero usage.
	body, err = EncodeResponse(&fantasy.Response{Finish: fantasy.FinishStop}, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"content":[]`)) || !bytes.Contains(body, []byte(`"usage":{"inputTokens":0,"outputTokens":0,"totalTokens":0}`)) {
		t.Errorf("empty reply: %s", body)
	}
	if _, err := EncodeResponse(nil, EncodeOptions{}); err == nil {
		t.Error("nil response encoded")
	}
	// A cut call stops on max_tokens and comes back Invalid.
	cut := &fantasy.Response{
		Finish:  fantasy.FinishStop,
		Message: fantasy.Message{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "t", Name: "save", Input: []byte(`"{\"a\":1"`), Invalid: true})}},
	}
	body, err = EncodeResponse(cut, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"stopReason":"max_tokens"`)) {
		t.Errorf("cut reply: %s", body)
	}
	g = readJSON(t, body, "m")
	call := g.Message.ToolCalls()[0]
	if g.Finish != fantasy.FinishLength || !call.Invalid || string(call.Input) != `"{}"` || call.ID != "t" {
		t.Errorf("cut call read back: %+v", g)
	}
	// A generated toolUseId is tooluse_-shaped.
	body, _ = EncodeResponse(&fantasy.Response{Finish: fantasy.FinishToolCalls, Message: fantasy.Message{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{Name: "f", Input: []byte(`{}`)})}}}, EncodeOptions{})
	if !bytes.Contains(body, []byte(`"toolUseId":"tooluse_`)) {
		t.Errorf("no generated toolUseId: %s", body)
	}
}

// readJSON reads a whole Converse reply through the v2 client.
func readJSON(t *testing.T, body []byte, model string) *fantasy.Response {
	t.Helper()
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: bodyRT{body: body, ctype: "application/json", hdr: http.Header{"X-Amzn-Requestid": {"rid"}}}}}}
	evs, err := readStream(t, c, model)
	if err != nil {
		t.Fatalf("client rejected the JSON reply: %v\n%s", err, body)
	}
	return gather(t, evs)
}

func TestEncodeErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		kind   fantasy.ErrorKind
		status int
		typ    string
		msg    string // the message the wire carries; "" keeps the provider's
	}{
		{fantasy.ErrUnknown, 500, "internalServerException", "upstream request failed"},
		{fantasy.ErrAuth, 403, "AccessDeniedException", "auth error"},
		{fantasy.ErrRateLimit, 429, "ThrottlingException", "rate limit error"},
		{fantasy.ErrQuota, 429, "ServiceQuotaExceededException", "quota error"},
		{fantasy.ErrOverloaded, 503, "ServiceUnavailableException", "overloaded error"},
		{fantasy.ErrTransient, 500, "ModelStreamErrorException", "upstream request failed"},
		{fantasy.ErrContextOverflow, 400, "ValidationException", ""},
		{fantasy.ErrInvalidRequest, 400, "ValidationException", ""},
		{fantasy.ErrNotFound, 404, "ResourceNotFoundException", "not found error"},
		{fantasy.ErrContentFilter, 400, "ValidationException", ""},
		{fantasy.ErrReasoningRejected, 400, "ValidationException", ""},
		{fantasy.ErrCanceled, 499, "OperationCanceledException", "request canceled"},
	} {
		t.Run(tc.kind.String(), func(t *testing.T) {
			status, _, body := EncodeError(fmt.Errorf("gateway: %w", &fantasy.Error{Kind: tc.kind, Message: "bad \"thing\""}))
			if status != tc.status {
				t.Fatalf("EncodeError = %d", status)
			}
			msg := tc.msg
			if msg == "" {
				msg = `bad \"thing\"`
			}
			want := `{"message":"` + msg + `","__type":"` + tc.typ + `"}`
			if string(body) != want {
				t.Fatalf("body %s, want %s", body, want)
			}
		})
	}
	// Internal text is redacted; defaults name the kind's cause.
	for _, tc := range []struct {
		err    error
		status int
		typ    string
		msg    string
	}{
		{errors.New("dial tcp 10.1.2.3:443: connection refused"), 500, "internalServerException", "upstream request failed"},
		{&fantasy.Error{Kind: fantasy.ErrTransient, Cause: errors.New("dial tcp 10.1.2.3:443")}, 500, "ModelStreamErrorException", "upstream request failed"},
		{context.DeadlineExceeded, 408, "ModelTimeoutException", "upstream request timed out"},
		{&fantasy.Error{Kind: fantasy.ErrContextOverflow}, 400, "ValidationException", "prompt is too long"},
		{&fantasy.Error{Kind: fantasy.ErrAuth, Message: "secret AKIAIOSFODNN7EXAMPLE"}, 403, "AccessDeniedException", "auth error"},
		{&fantasy.Error{Kind: fantasy.ErrQuota, Message: "secret org-123"}, 429, "ServiceQuotaExceededException", "quota error"},
		{&fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "arn:aws:bedrock:123456789012:secret"}, 503, "ServiceUnavailableException", "overloaded error"},
		{&fantasy.Error{Kind: fantasy.ErrUnknown, Message: "<html>secret proxy</html>"}, 500, "internalServerException", "upstream request failed"},
	} {
		status, _, body := EncodeError(tc.err)
		if status != tc.status || !bytes.Contains(body, []byte(`"__type":"`+tc.typ+`"`)) || !bytes.Contains(body, []byte(`"message":"`+tc.msg+`"`)) {
			t.Errorf("EncodeError(%v) = %d %s", tc.err, status, body)
		}
		if bytes.Contains(body, []byte("secret")) || bytes.Contains(body, []byte("AKIA")) || bytes.Contains(body, []byte("arn:aws")) {
			t.Errorf("internal error text reached the client: %s", body)
		}
	}
}

// shortWriter fails after n bytes, as a connection closed mid-message does.
type shortWriter struct{ n int }

func (w *shortWriter) Write(p []byte) (int, error) {
	if len(p) > w.n {
		return w.n, io.ErrClosedPipe
	}
	w.n -= len(p)
	return len(p), nil
}

// TestServerStreamWriteFailureEndsStream: a write that fails may leave part
// of a message on the wire, after which a reader cannot find the next one,
// so nothing more is written, not even the exception.
func TestServerStreamWriteFailureEndsStream(t *testing.T) {
	w := &shortWriter{n: 10}
	e := NewStreamEncoder(w, EncodeOptions{})
	if err := e.Event(reviewStart()); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("got %v, want the write error", err)
	}
	w.n = 1 << 20 // the writer recovers; the stream does not
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); !errors.Is(err, servercodec.ErrStreamFailed) {
		t.Errorf("Event after a failed write: %v", err)
	}
	if err := e.Fail(io.ErrClosedPipe); !errors.Is(err, servercodec.ErrStreamFailed) {
		t.Errorf("Fail after a failed write: %v", err)
	}
	if w.n != 1<<20 {
		t.Error("something was written after the failure")
	}
}

// TestServerStreamFlushesEachEvent: a client gets every message as it is
// made, through a wrapping writer too.
func TestServerStreamFlushesEachEvent(t *testing.T) {
	rec := httptest.NewRecorder()
	e := NewStreamEncoder(struct {
		io.Writer
		http.Flusher
	}{rec, rec}, EncodeOptions{})
	if err := e.Event(reviewStart()); err != nil {
		t.Fatal(err)
	}
	if !rec.Flushed || len(readFrames(rec.Body.Bytes())) != 1 {
		t.Errorf("messageStart not flushed: %v %q", rec.Flushed, rec.Body)
	}
}

// errFlushBuffer is a writer whose Flush reports err.
type errFlushBuffer struct {
	bytes.Buffer
	err error
}

func (w *errFlushBuffer) Flush() error { return w.err }

// TestServerStreamExplicitFlushSticky: a failed Flush ends the stream as a
// failed write does.
func TestServerStreamExplicitFlushSticky(t *testing.T) {
	w := new(errFlushBuffer)
	e := NewStreamEncoder(w, EncodeOptions{})
	if err := e.Event(reviewStart()); err != nil {
		t.Fatal(err)
	}
	if err := e.Flush(); err != nil {
		t.Fatal(err)
	}
	w.err = io.ErrClosedPipe
	if err := e.Flush(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Flush = %v", err)
	}
	w.err = nil
	n := w.Len()
	if err := e.Event(reviewTextPart(0, "a")[0]); err == nil {
		t.Error("Event after a failed Flush succeeded")
	}
	if err := e.Fail(errors.New("x")); err == nil {
		t.Error("Fail after a failed Flush succeeded")
	}
	if w.Len() != n {
		t.Errorf("wrote after a failed Flush: %d bytes", w.Len()-n)
	}
}
