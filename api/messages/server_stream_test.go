package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

// serverStream encodes events as a gateway would and reads the result back
// with the v2 client, which checks the stream contract on the way.
func serverStream(t *testing.T, events []fantasy.Event, opts StreamOptions) (wire []byte, again []fantasy.Event) {
	t.Helper()
	var out bytes.Buffer
	e := NewStreamEncoder(&out, opts)
	for _, ev := range events {
		if err := streamEvent(e, ev); err != nil {
			t.Fatalf("encoding %+v: %v", ev, err)
		}
	}
	model := opts.Model
	for _, ev := range events {
		if ev.Kind == fantasy.EventStart && ev.Info != nil && model == "" {
			model = ev.Info.Model
		}
	}
	var again2 []fantasy.Event
	for ev, err := range fantasytest.Check(t, API, serverClient(out.Bytes(), true)).Stream(t.Context(), &fantasy.Request{Model: model}) {
		if err != nil {
			t.Fatalf("client rejected the stream: %v\n%s", err, out.Bytes())
		}
		again2 = append(again2, ev)
	}
	return out.Bytes(), again2
}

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

var serverTextEvents = []fantasy.Event{
	{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}},
	{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 110, CacheReadTokens: 100}},
	{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
	{Kind: fantasy.EventTextDelta, Index: 0, Delta: "Hel"},
	{Kind: fantasy.EventTextDelta, Index: 0, Delta: "lo"},
	{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "Hello"}},
	{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{OutputTokens: 2}},
	{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
}

func TestServerStreamEvents(t *testing.T) {
	wire, again := serverStream(t, serverTextEvents, StreamOptions{})
	want := []string{"message_start", "content_block_start", "content_block_delta", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	if got := wireEvents(t, wire); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("events %v, want %v", got, want)
	}
	for _, s := range []string{
		`"type":"message_start"`, `"content":[]`, `"stop_reason":null`, `"role":"assistant"`, `"id":"msg_1"`, `"model":"claude-x"`,
		`"input_tokens":10`, `"cache_read_input_tokens":100`, `"output_tokens":0`, // input usage counts come from message_start
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`,
	} {
		if !bytes.Contains(wire, []byte(s)) {
			t.Errorf("stream lacks %s:\n%s", s, wire)
		}
	}
	checkEvents(t, serverTextEvents, again, false)
}

func TestServerStreamThinkingAndTools(t *testing.T) {
	sig := []byte("c2lnbmF0dXJl")
	call := &fantasy.ToolCall{ID: "toolu_a", Name: "get_weather", Input: jsontext.Value(`{"city":"Paris","unit":"°C"}`)}
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_fixed", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{}}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "let me "},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "think"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "let me think", Signature: sig}}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Encrypted: []byte("ZW5jcnlwdGVk")}}},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_a", Name: "get_weather"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"city":`},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `"Paris",`},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: call}}, // the rest arrives with the part
		{Kind: fantasy.EventPartStart, Index: 3, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_b", Name: "get_time", Input: jsontext.Value(`{}`)}}},
		{Kind: fantasy.EventPartEnd, Index: 3, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_b", Name: "get_time", Input: jsontext.Value(`{}`)}}}, // no deltas: the whole input at the end
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	wire, again := serverStream(t, events, StreamOptions{ID: "msg_fixed"})
	for _, s := range []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"let me "}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2lnbmF0dXJl"}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"ZW5jcnlwdGVk"}}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_a","name":"get_weather","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"Paris\","}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"unit\":\"°C\"}"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
		`"stop_reason":"tool_use"`, `"id":"msg_fixed"`,
	} {
		if !bytes.Contains(wire, []byte(s)) {
			t.Errorf("stream lacks %s:\n%s", s, wire)
		}
	}
	if bytes.Count(wire, []byte(`"type":"content_block_stop"`)) != 4 || strings.Count(string(wire), "event: message_stop") != 1 {
		t.Errorf("blocks not each stopped:\n%s", wire)
	}
	checkEvents(t, events, again, false)
}

func TestServerStreamInvalidToolCall(t *testing.T) {
	// Recorded shape: the input was cut inside the JSON, the block never got
	// its content_block_stop, and the message stopped on max_tokens.
	partial := `{"text":"every number`
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_3", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_cut", Name: "save"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: partial},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_cut", Name: "save", Input: jsontext.Value(fmt.Sprintf("%q", partial)), Invalid: true}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishLength},
	}
	wire, again := serverStream(t, events, StreamOptions{})
	if got := wireEvents(t, wire); strings.Join(got, " ") != "message_start content_block_start content_block_delta message_delta message_stop" {
		t.Errorf("events %v, want no content_block_stop for the cut block", got)
	}
	for _, s := range []string{`{"type":"input_json_delta","partial_json":"{\"text\":\"every number"}`, `"stop_reason":"max_tokens"`} {
		if !bytes.Contains(wire, []byte(s)) {
			t.Errorf("stream lacks %s:\n%s", s, wire)
		}
	}
	calls := gather(t, again).Message.ToolCalls()
	if len(calls) != 1 || !calls[0].Invalid || string(calls[0].Input) != fmt.Sprintf("%q", partial) {
		t.Errorf("cut call did not survive: %+v", calls)
	}
	// Without the deltas: the part alone carries the partial input.
	events = []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_3", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_cut", Name: "save"}}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_cut", Name: "save", Input: jsontext.Value(fmt.Sprintf("%q", partial)), Invalid: true}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}, // a cut call forces max_tokens whatever the finish says
	}
	wire, again = serverStream(t, events, StreamOptions{})
	if !bytes.Contains(wire, []byte(`"stop_reason":"max_tokens"`)) || strings.Count(string(wire), "content_block_stop") != 0 {
		t.Errorf("cut call not reported:\n%s", wire)
	}
	if got := gather(t, again); got.Finish != fantasy.FinishLength || !got.Message.ToolCalls()[0].Invalid {
		t.Errorf("cut call did not come back Invalid and cut: %+v", got)
	}
}

func TestServerStreamSplitUTF8(t *testing.T) {
	const emoji = "😀"
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_5", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "a" + emoji[:1]},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: emoji[1:] + "b"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "a" + emoji + "b"}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{}}},
		{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: emoji[:2]},
		{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: emoji[2:]},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: emoji, Signature: []byte("s")}}},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"emoji":"` + emoji[:1]},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: emoji[1:] + `"}`},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f", Input: jsontext.Value(`{"emoji":"` + emoji + `"}`)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	wire, again := serverStream(t, events, StreamOptions{})
	for _, s := range []string{`"text":"a"`, `"text":"😀b"`, `"thinking":"😀"`, `"partial_json":"{\"emoji\":\""}`, `"partial_json":"😀\"}"`} {
		if !bytes.Contains(wire, []byte(s)) {
			t.Errorf("stream lacks %s:\n%s", s, wire)
		}
	}
	// A partial rune is held, never replaced: U+FFFD appears nowhere.
	if bytes.Contains(wire, []byte("\uFFFD")) || bytes.Contains(wire, []byte(`\ufffd`)) {
		t.Errorf("a split rune was replaced:\n%s", wire)
	}
	checkEvents(t, events, again, false)
}

func TestServerStreamEmptyAndProviderParts(t *testing.T) {
	producer := fantasy.ProducerOf(API, "claude-x")
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_6", Model: "claude-x"}},
		{Kind: fantasy.EventKeepalive},
		// An empty text part carries nothing: no block is written for it.
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.Provider{Producer: producer, Type: "web_search_tool_result"}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.Provider{Producer: producer, Type: "web_search_tool_result", Data: jsontext.Value(`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://x","title":"t","encrypted_content":"e","page_age":null}]}`)}}},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "found it", Annotations: []fantasy.Annotation{
			{Producer: producer, Type: "web_search_result_location", URL: "https://x", Title: "t", Start: -1, End: -1, Raw: jsontext.Value(`{"type":"web_search_result_location","url":"https://x","title":"t","encrypted_index":"e","cited_text":"found"}`)},
		}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishContentFilter},
	}
	wire, again := serverStream(t, events, StreamOptions{})
	if got := wireEvents(t, wire); strings.Join(got, " ") != "message_start ping content_block_start content_block_stop content_block_start content_block_delta content_block_delta content_block_stop message_delta message_stop" {
		t.Errorf("events %v", got)
	}
	for _, s := range []string{
		`{"type":"ping"}`, `"type":"web_search_tool_result"`, `"encrypted_index":"e"`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","url":"https://x","title":"t","encrypted_index":"e","cited_text":"found"}}}`,
		`"stop_reason":"refusal"`,
	} {
		if !bytes.Contains(wire, []byte(s)) {
			t.Errorf("stream lacks %s:\n%s", s, wire)
		}
	}
	if !strings.HasPrefix(string(wire), "event: message_start\n") {
		t.Errorf("the stream does not open with message_start:\n%s", wire)
	}
	checkEvents(t, append(events[:2], events[4:]...), again, false) // the empty text part wrote nothing
}

func TestServerStreamUsageOptionAndRawStop(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_7", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "x"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishUnknown, Info: &fantasy.ResponseInfo{FinishRaw: "pause_turn"}},
	}
	wire, again := serverStream(t, events, StreamOptions{Usage: true, Model: "claude-alias"})
	if !bytes.Contains(wire, []byte(`"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0}`)) || !bytes.Contains(wire, []byte(`"stop_reason":"pause_turn"`)) || !bytes.Contains(wire, []byte(`"model":"claude-alias"`)) {
		t.Errorf("usage, stop reason or model missing:\n%s", wire)
	}
	checkEvents(t, events, again, false)
	wire, _ = serverStream(t, serverTextEvents, StreamOptions{})
	if bytes.Contains(wire, []byte(`"input_tokens"`)) && strings.Count(string(wire), `"input_tokens"`) != 1 {
		t.Errorf("usage off: input counters repeated in message_delta:\n%s", wire)
	}
}

func TestServerStreamFail(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, StreamOptions{})
	if err := streamEvent(e, serverTextEvents[0]); err != nil {
		t.Fatal(err)
	}
	if err := streamEvent(e, serverTextEvents[2]); err != nil {
		t.Fatal(err)
	}
	if err := e.Fail(&fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "Overloaded"}); err != nil {
		t.Fatal(err)
	}
	wire := out.String()
	if !strings.Contains(wire, `event: error`+"\n"+`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`) || strings.Contains(wire, "message_stop") || strings.Contains(wire, "content_block_stop") {
		t.Errorf("error stream:\n%s", wire)
	}
	// The failed state is sticky: nothing more is written.
	for _, tc := range []struct {
		name    string
		call    func() error
		wantErr bool
	}{
		{"start", func() error { return e.Start(fantasy.ResponseInfo{}) }, true},
		{"event", func() error { return e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"}) }, true},
		{"finish", func() error { return e.Finish(fantasy.Event{Kind: fantasy.EventFinish}) }, true},
		{"fail", func() error { return e.Fail(errors.New("again")) }, true},
		{"unknown event", func() error { return e.Event(fantasy.Event{Kind: fantasy.EventKind(99)}) }, true},
		{"flush", func() error { return e.Flush() }, false},
	} {
		if err := tc.call(); (err != nil) != tc.wantErr {
			t.Errorf("%s after Fail: error %v, want error %v", tc.name, err, tc.wantErr)
		}
	}
	if out.String() != wire {
		t.Errorf("something was written after the error event:\n%s", out.String())
	}
	// The client reports the error and no finish.
	_, err := collect(t, serverClient(out.Bytes(), true).Stream(t.Context(), &fantasy.Request{Model: "claude-x"}))
	if err == nil || fantasy.KindOf(err) != fantasy.ErrOverloaded {
		t.Errorf("client did not see the error: %v", err)
	}
	// An error before any output needs no message_start.
	out.Reset()
	e = NewStreamEncoder(&out, StreamOptions{})
	if err := e.Fail(errors.New("dial tcp 10.0.0.1: secret")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "message_start") || strings.Contains(out.String(), "10.0.0.1") {
		t.Errorf("error before output:\n%s", out.String())
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestServerStreamDisconnect(t *testing.T) {
	e := NewStreamEncoder(failingWriter{err: io.ErrClosedPipe}, StreamOptions{})
	if err := e.Start(fantasy.ResponseInfo{Model: "m"}); err != nil {
		t.Fatal("Start buffers, it writes nothing:", err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}}); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func() error{
		"text":   func() error { return e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"}) },
		"finish": func() error { return e.Finish(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}) },
	} {
		if err := f(); !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("%s on a closed connection: %v", name, err)
		}
	}
	// A writer that fails mid-way stops the stream; later calls do not
	// retry it.
	if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "y"}); err == nil {
		t.Errorf("writing to a closed connection succeeded")
	}
}

type flushWriter struct {
	bytes.Buffer
	flushes int
}

func (w *flushWriter) Flush() { w.flushes++ }

func TestServerStreamFlush(t *testing.T) {
	w := new(flushWriter)
	e := NewStreamEncoder(w, StreamOptions{})
	if err := e.Start(fantasy.ResponseInfo{Model: "m"}); err != nil {
		t.Fatal(err)
	}
	// Nothing is written before the first output: the input usage that
	// follows Start belongs in message_start.
	if w.flushes != 0 {
		t.Fatalf("Start wrote %d events", w.flushes)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 3}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	if w.flushes != 3 { // message_start, message_delta, message_stop
		t.Fatalf("three events flushed %d times:\n%s", w.flushes, w.String())
	}
	if !bytes.Contains(w.Bytes(), []byte(`"input_tokens":3`)) {
		t.Errorf("usage after Start was lost:\n%s", w.String())
	}
	if err := e.Flush(); err != nil {
		t.Fatal(err)
	}
	if w.flushes != 4 {
		t.Errorf("Flush did not reach the writer: %d", w.flushes)
	}
}

func TestServerStreamRejectsBadEvents(t *testing.T) {
	for name, ev := range map[string]fantasy.Event{
		"start without info": {Kind: fantasy.EventStart},
		"delta before part":  {Kind: fantasy.EventTextDelta, Index: 1, Delta: "x"},
		"end without part":   {Kind: fantasy.EventPartEnd, Index: 0},
		"tool without call":  {Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall}},
	} {
		e := NewStreamEncoder(io.Discard, StreamOptions{})
		var err error
		if ev.Kind == fantasy.EventPartEnd {
			err = e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}})
		}
		if err == nil {
			err = e.Event(ev)
		}
		if fe, ok := err.(*fantasy.Error); err == nil || !ok || fe.Kind != fantasy.ErrInvalidRequest {
			t.Errorf("%s: got %v, want ErrInvalidRequest", name, err)
		}
	}
}
