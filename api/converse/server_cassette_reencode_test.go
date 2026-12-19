package converse_test

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/transport"
)

// TestServerReencodeCassettes re-encodes every recorded Converse reply: the
// v2 client reads the recording into events, the server encoders write
// those events back, and the client reads the result into the same events.
// Every recorded reply is streamed (there are no whole /converse replies in
// the corpus); the whole encoder is exercised on the response each stream
// collects, read back through the client's non-streaming replay.
func TestServerReencodeCassettes(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "v2", "converse-*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var streamed, whole int
	var compacted, cutLost int
	for _, file := range files {
		is, err := cassette.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		for i := range is {
			in := &is[i]
			model, ok := recordedModel(in)
			if !ok || in.Response.Code != 200 {
				continue
			}
			streamed++
			name := file + " interaction " + string(rune('0'+i))
			t.Run(name, func(t *testing.T) {
				want := readEvents(t, in.ResponseBody(), model, in.Response.Headers)
				if len(want) == 0 {
					t.Fatal("no events in the recording")
				}
				frames := encodeRecorded(t, want)
				got := readEvents(t, frames, model, in.Response.Headers)
				checkStream(t, want, got)
				whole++
				resp := gather(t, want)
				body, err := converse.EncodeResponse(resp)
				if err != nil {
					t.Fatal(err)
				}
				gotWhole := readEvents(t, body, model, in.Response.Headers, "application/json")
				compacted += checkWhole(t, want, gotWhole, &cutLost)
			})
		}
	}
	if streamed == 0 {
		t.Fatal("no Converse streams found")
	}
	t.Logf("re-encoded %d recorded streams and %d whole replies from them (pinned losses: %d compacted inputs, %d cut calls whose partial arguments a whole reply cannot carry)", streamed, whole, compacted, cutLost)
}

// recordedModel returns the model of a Converse-stream URL path.
func recordedModel(in *cassette.Interaction) (string, bool) {
	i := strings.Index(in.Request.URL, "/model/")
	if i < 0 {
		return "", false
	}
	id, method, ok := strings.Cut(in.Request.URL[i+len("/model/"):], "/converse")
	if !ok || method != "-stream" {
		return "", false
	}
	model, err := url.PathUnescape(id)
	return model, err == nil
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// readEvents reads body as the v2 client does, through the Bedrock
// eventstream reader when the content type says so.
func readEvents(t *testing.T, body []byte, model string, header http.Header, ctypes ...string) []fantasy.Event {
	t.Helper()
	ctype := "application/vnd.amazon.eventstream"
	if len(ctypes) > 0 {
		ctype = ctypes[0]
	}
	h := http.Header{"Content-Type": {ctype}}
	if id := header.Get("X-Amzn-Requestid"); id != "" {
		h.Set("X-Amzn-Requestid", id)
	}
	c := &converse.Client{
		Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			io.Copy(io.Discard, r.Body)
			r.Body.Close()
			return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
		})}},
		Adapter: bedrock.ConverseAdapter(),
	}
	var out []fantasy.Event
	for ev, err := range fantasytest.Check(t, converse.API, c).Stream(t.Context(), &fantasy.Request{Model: model, MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if err != nil {
			t.Fatalf("client rejected the reply: %v\nbody %q", err, body)
		}
		out = append(out, ev)
	}
	return out
}

// encodeRecorded writes events back as eventstream frames.
func encodeRecorded(t *testing.T, events []fantasy.Event) []byte {
	t.Helper()
	e := converse.NewStreamEncoder(converse.StreamOptions{})
	var body []byte
	add := func(ps [][]byte, err error) {
		if err != nil {
			t.Fatalf("encoding: %v", err)
		}
		for _, p := range ps {
			body = append(body, eventFrame(eventTypeOf(p), p)...)
		}
	}
	for _, ev := range events {
		switch ev.Kind {
		case fantasy.EventStart:
			if ev.Info == nil {
				t.Fatal("start without info")
			}
			p, err := e.Start(*ev.Info)
			if err != nil {
				t.Fatal(err)
			}
			if p != nil {
				add([][]byte{p}, nil)
			}
		case fantasy.EventFinish:
			ps, err := e.Finish(ev)
			add(ps, err)
		default:
			ps, err := e.Event(ev)
			add(ps, err)
		}
	}
	return body
}

// eventTypeOf names the eventstream :event-type a payload implies.
func eventTypeOf(p []byte) string {
	switch {
	case bytes.Contains(p, []byte(`"role"`)):
		return converse.EventMessageStart
	case bytes.Contains(p, []byte(`"start"`)):
		return converse.EventContentBlockStart
	case bytes.Contains(p, []byte(`"delta"`)):
		return converse.EventContentBlockDelta
	case bytes.Contains(p, []byte(`"stopReason"`)):
		return converse.EventMessageStop
	case bytes.Contains(p, []byte(`"usage"`)):
		return converse.EventMetadata
	default:
		return converse.EventContentBlockStop
	}
}

// eventFrame writes one AWS eventstream message.
func eventFrame(typ string, payload []byte) []byte {
	headers := appendHeader(nil, ":event-type", typ)
	headers = appendHeader(headers, ":content-type", "application/json")
	headers = appendHeader(headers, ":message-type", "event")
	total := 12 + len(headers) + len(payload) + 4
	msg := make([]byte, 12, total)
	binary.BigEndian.PutUint32(msg, uint32(total))
	binary.BigEndian.PutUint32(msg[4:], uint32(len(headers)))
	binary.BigEndian.PutUint32(msg[8:], crc32.ChecksumIEEE(msg[:8]))
	msg = append(msg, headers...)
	msg = append(msg, payload...)
	return binary.BigEndian.AppendUint32(msg, crc32.Update(crc32.ChecksumIEEE(msg[:8]), crc32.IEEETable, msg[8:]))
}

func appendHeader(dst []byte, name, value string) []byte {
	dst = append(dst, byte(len(name)))
	dst = append(dst, name...)
	dst = append(dst, 7) // string
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(value)))
	return append(dst, value...)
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

// checkStream requires the same events, usage events excluded (the encoder
// folds them into metadata) and delta boundaries otherwise kept.
func checkStream(t *testing.T, want, got []fantasy.Event) {
	t.Helper()
	checkResponse(t, want, got)
	filter := func(evs []fantasy.Event) []fantasy.Event {
		var out []fantasy.Event
		for _, ev := range evs {
			if ev.Kind != fantasy.EventUsage && ev.Kind != fantasy.EventKeepalive {
				out = append(out, ev)
			}
		}
		return out
	}
	w, g := filter(want), filter(got)
	if len(w) != len(g) {
		t.Fatalf("events: got %d, want %d\ngot  %+v\nwant %+v", len(g), len(w), g, w)
	}
	for i := range w {
		a, b := w[i], g[i]
		if a.Kind != b.Kind || a.Index != b.Index || a.Delta != b.Delta {
			t.Errorf("event %d: got %v[%d] %q, want %v[%d] %q", i, b.Kind, b.Index, b.Delta, a.Kind, a.Index, a.Delta)
		}
	}
}

// checkWhole compares a whole-reply round trip. Two losses are pinned: the
// encoder compacts a tool input's JSON, and a whole reply cannot carry a cut
// tool call's partial arguments, so an Invalid call comes back with its
// empty input instead.
func checkWhole(t *testing.T, want, got []fantasy.Event, cutLost *int) int {
	t.Helper()
	checkResponseMode(t, want, got, true)
	w, g := gather(t, want), gather(t, got)
	var compacted int
	for i := range w.Message.Parts {
		a, b := &w.Message.Parts[i], &g.Message.Parts[i]
		if a.ToolCall == nil || b.ToolCall == nil {
			continue
		}
		if b.ToolCall.Invalid {
			if !a.ToolCall.Invalid {
				t.Fatalf("part %d became Invalid: %+v", i, b.ToolCall)
			}
			if !bytes.Equal(a.ToolCall.Input, b.ToolCall.Input) {
				*cutLost++
			}
			continue
		}
		if len(cassette.BodyDiff(b.ToolCall.Input, a.ToolCall.Input)) != 0 {
			t.Errorf("part %d input JSON: got %s, want %s", i, b.ToolCall.Input, a.ToolCall.Input)
		}
		if !bytes.Equal(a.ToolCall.Input, b.ToolCall.Input) {
			compacted++
		}
	}
	return compacted
}

// checkResponse compares the collected response and its finish and usage.
func checkResponse(t *testing.T, want, got []fantasy.Event) {
	checkResponseMode(t, want, got, false)
}

func checkResponseMode(t *testing.T, want, got []fantasy.Event, semanticInputs bool) {
	t.Helper()
	w, g := gather(t, want), gather(t, got)
	if w.Finish != g.Finish || w.Usage != g.Usage || w.Info.ID != "" && w.Info.ID != g.Info.ID || w.Info.FinishRaw != "" && w.Info.FinishRaw != g.Info.FinishRaw || w.Info.FinishMessage != g.Info.FinishMessage {
		t.Errorf("response: got finish %v raw %q msg %q usage %+v id %q, want finish %v raw %q msg %q usage %+v id %q", g.Finish, g.Info.FinishRaw, g.Info.FinishMessage, g.Usage, g.Info.ID, w.Finish, w.Info.FinishRaw, w.Info.FinishMessage, w.Usage, w.Info.ID)
	}
	if len(w.Message.Parts) != len(g.Message.Parts) {
		t.Fatalf("parts: got %d, want %d\ngot  %+v\nwant %+v", len(g.Message.Parts), len(w.Message.Parts), g.Message.Parts, w.Message.Parts)
	}
	for i := range w.Message.Parts {
		a, b := &w.Message.Parts[i], &g.Message.Parts[i]
		if a.Kind != b.Kind || a.Text != b.Text {
			t.Errorf("part %d: got %v %q, want %v %q", i, b.Kind, b.Text, a.Kind, a.Text)
		}
		if (a.Reasoning == nil) != (b.Reasoning == nil) || a.Reasoning != nil && (a.Reasoning.Text != b.Reasoning.Text || !bytes.Equal(a.Reasoning.Signature, b.Reasoning.Signature) || !bytes.Equal(a.Reasoning.Encrypted, b.Reasoning.Encrypted)) {
			t.Errorf("part %d reasoning: got %+v, want %+v", i, b.Reasoning, a.Reasoning)
		}
		if a.ToolCall == nil || b.ToolCall == nil {
			if (a.ToolCall == nil) != (b.ToolCall == nil) {
				t.Errorf("part %d call: got %+v, want %+v", i, b.ToolCall, a.ToolCall)
			}
			continue
		}
		sameInput := bytes.Equal(a.ToolCall.Input, b.ToolCall.Input)
		if semanticInputs && (len(cassette.BodyDiff(b.ToolCall.Input, a.ToolCall.Input)) == 0 || a.ToolCall.Invalid && b.ToolCall.Invalid) {
			sameInput = true
		}
		if a.ToolCall.ID != b.ToolCall.ID || a.ToolCall.Name != b.ToolCall.Name || !sameInput || a.ToolCall.Invalid != b.ToolCall.Invalid {
			t.Errorf("part %d call: got %+v, want %+v", i, b.ToolCall, a.ToolCall)
		}
	}
}
