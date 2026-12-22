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
	"charm.land/fantasy/v2/internal/servercodec"
)

// serverStream encodes events as a gateway would and reads the result back
// with the v2 client, which checks the stream contract on the way.
func serverStream(t *testing.T, events []fantasy.Event, opts EncodeOptions) (wire []byte, again []fantasy.Event) {
	t.Helper()
	var out bytes.Buffer
	e := NewStreamEncoder(&out, opts)
	for _, ev := range events {
		if err := e.Event(ev); err != nil {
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
	wire, again := serverStream(t, serverTextEvents, EncodeOptions{})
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
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{})}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "let me "},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "think"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: "let me think", Signature: sig})}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{})}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Encrypted: []byte("ZW5jcnlwdGVk")})}},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_a", Name: "get_weather"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"city":`},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `"Paris",`},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: call}}, // the rest arrives with the part
		{Kind: fantasy.EventPartStart, Index: 3, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_b", Name: "get_time", Input: jsontext.Value(`{}`)}}},
		{Kind: fantasy.EventPartEnd, Index: 3, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_b", Name: "get_time", Input: jsontext.Value(`{}`)}}}, // no deltas: the whole input at the end
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	wire, again := serverStream(t, events, EncodeOptions{ID: "msg_fixed"})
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
	wire, again := serverStream(t, events, EncodeOptions{})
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
	wire, again = serverStream(t, events, EncodeOptions{})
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
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{})}},
		{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: emoji[:2]},
		{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: emoji[2:]},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: emoji, Signature: []byte("s")})}},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"emoji":"` + emoji[:1]},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: emoji[1:] + `"}`},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f", Input: jsontext.Value(`{"emoji":"` + emoji + `"}`)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	wire, again := serverStream(t, events, EncodeOptions{})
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

// TestServerStreamInterleavedSplitUTF8: two parts stream at once, each with
// a rune cut across two of its deltas. Each part carries its own tail, so
// the interleaving completes both runes: one part's held bytes are neither
// clobbered nor flushed as U+FFFD by the other part's delta.
func TestServerStreamInterleavedSplitUTF8(t *testing.T) {
	const emoji = "😀" // F0 9F 98 80
	const euro = "€"  // E2 82 AC
	t.Run("text", func(t *testing.T) {
		events := []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_i", Model: "claude-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x" + emoji[:2]},
			{Kind: fantasy.EventTextDelta, Index: 1, Delta: "y" + euro[:1]},
			{Kind: fantasy.EventTextDelta, Index: 0, Delta: emoji[2:]},
			{Kind: fantasy.EventTextDelta, Index: 1, Delta: euro[1:]},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "x" + emoji}},
			{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "y" + euro}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}
		wire, again := serverStream(t, events, EncodeOptions{})
		if bytes.Contains(wire, []byte("\uFFFD")) || bytes.Contains(wire, []byte(`\ufffd`)) {
			t.Fatalf("an interleaved split rune was replaced:\n%s", wire)
		}
		parts := gather(t, again).Message.Parts
		if len(parts) != 2 || parts[0].Text != "x"+emoji || parts[1].Text != "y"+euro {
			t.Fatalf("interleaved runes corrupted: %+v", parts)
		}
		checkEvents(t, events, again, false)
	})
	t.Run("tool input", func(t *testing.T) {
		call := func(id string) *fantasy.Part {
			return &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: "f"}}
		}
		full := func(id, in string) *fantasy.Part {
			return &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: "f", Input: jsontext.Value(in)}}
		}
		events := []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_i", Model: "claude-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: call("a")},
			{Kind: fantasy.EventPartStart, Index: 1, Part: call("b")},
			{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: `{"v":"x` + emoji[:2]},
			{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `{"v":"y` + euro[:1]},
			{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: emoji[2:] + "\"}"},
			{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: euro[1:] + "\"}"},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: full("a", `{"v":"x`+emoji+`"}`)},
			{Kind: fantasy.EventPartEnd, Index: 1, Part: full("b", `{"v":"y`+euro+`"}`)},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
		}
		wire, again := serverStream(t, events, EncodeOptions{})
		if bytes.Contains(wire, []byte("\uFFFD")) || bytes.Contains(wire, []byte(`\ufffd`)) {
			t.Fatalf("an interleaved split rune was replaced:\n%s", wire)
		}
		checkEvents(t, events, again, false)
	})
}

func TestServerStreamEmptyAndProviderParts(t *testing.T) {
	producer := fantasy.ProducerOf(API, "claude-x")
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_6", Model: "claude-x"}},
		{Kind: fantasy.EventKeepalive},
		// An empty text part carries nothing: no block is written for it.
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: "web_search_tool_result"}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: "web_search_tool_result", Data: jsontext.Value(`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://x","title":"t","encrypted_content":"e","page_age":null}]}`)}}},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "found it", Annotations: []fantasy.Annotation{
			{Producer: producer, Type: "web_search_result_location", URL: "https://x", Title: "t", Start: -1, End: -1, Raw: jsontext.Value(`{"type":"web_search_result_location","url":"https://x","title":"t","encrypted_index":"e","cited_text":"found"}`)},
		}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishContentFilter},
	}
	wire, again := serverStream(t, events, EncodeOptions{})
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

func TestServerStreamModelAndRawStop(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_7", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "x"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishUnknown, Info: &fantasy.ResponseInfo{FinishRaw: "pause_turn"}},
	}
	wire, again := serverStream(t, events, EncodeOptions{Model: "claude-alias"})
	if !bytes.Contains(wire, []byte(`"stop_reason":"pause_turn"`)) || !bytes.Contains(wire, []byte(`"model":"claude-alias"`)) {
		t.Errorf("stop reason or model missing:\n%s", wire)
	}
	checkEvents(t, events, again, false)
	wire, _ = serverStream(t, serverTextEvents, EncodeOptions{})
	if strings.Count(string(wire), `"input_tokens"`) != 1 {
		t.Errorf("input counters repeated in message_delta:\n%s", wire)
	}
}

func TestServerStreamFail(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{})
	if err := e.Event(serverTextEvents[0]); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(serverTextEvents[2]); err != nil {
		t.Fatal(err)
	}
	if err := e.Fail(&fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "Overloaded"}); err != nil {
		t.Fatal(err)
	}
	wire := out.String()
	if !strings.Contains(wire, `event: error`+"\n"+`data: {"type":"error","error":{"type":"overloaded_error","message":"overloaded error"}}`) || strings.Contains(wire, "message_stop") || strings.Contains(wire, "content_block_stop") {
		t.Errorf("error stream:\n%s", wire)
	}
	// The failed state is sticky: nothing more is written.
	for _, tc := range []struct {
		name    string
		call    func() error
		wantErr bool
	}{
		{"start", func() error { return e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}}) }, true},
		{"event", func() error { return e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"}) }, true},
		{"finish", func() error { return e.Event(fantasy.Event{Kind: fantasy.EventFinish}) }, true},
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
	e = NewStreamEncoder(&out, EncodeOptions{})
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
	e := NewStreamEncoder(failingWriter{err: io.ErrClosedPipe}, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal("Start buffers, it writes nothing:", err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"}); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("text on a closed connection: %v", err)
	}
	// A writer that fails mid-way stops the stream; later calls do not
	// retry it.
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); !errors.Is(err, servercodec.ErrStreamFailed) {
		t.Errorf("finish after a failed write: %v", err)
	}
}

type flushWriter struct {
	bytes.Buffer
	flushes int
}

func (w *flushWriter) Flush() { w.flushes++ }

func TestServerStreamFlush(t *testing.T) {
	w := new(flushWriter)
	e := NewStreamEncoder(w, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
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
		e := NewStreamEncoder(io.Discard, EncodeOptions{})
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

// thinkingOf is a reasoning made by this API's model claude-x, as a client
// of this API stamps the parts of its streams.
func thinkingOf(r fantasy.Reasoning) *fantasy.Reasoning {
	r.Producer = fantasy.ProducerOf(API, "claude-x")
	return &r
}

// TestServerStreamSplitRuneAtPartEnd: the last delta before a part's end
// ends inside a rune and the end carries the part's whole content. The
// whole content completes the rune: the bytes held from the delta must not
// be written again ahead of it, which the client read as U+FFFD and a
// double.
func TestServerStreamSplitRuneAtPartEnd(t *testing.T) {
	const euro = "€" // E2 82 AC
	cases := []struct {
		name  string
		scale func(d string) []fantasy.Event
	}{
		{"text", func(d string) []fantasy.Event {
			return []fantasy.Event{
				{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
				{Kind: fantasy.EventTextDelta, Index: 0, Delta: d},
				{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "a€b"}},
			}
		}},
		{"thinking", func(d string) []fantasy.Event {
			return []fantasy.Event{
				{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{})}},
				{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: d},
				{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: "a€b", Signature: []byte("sig")})}},
			}
		}},
		{"tool input", func(d string) []fantasy.Event {
			return []fantasy.Event{
				{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f"}}},
				{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: d},
				{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f", Input: jsontext.Value(`{"a":"€"}`)}}},
			}
		}},
		// A call cut inside its arguments: the partial text is the call's
		// input as a JSON string, with the rune completed by the adapter.
		{"cut tool input", func(d string) []fantasy.Event {
			return []fantasy.Event{
				{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f"}}},
				{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: d},
				{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f", Input: jsontext.Value(`"{\"city\":\"M€"`), Invalid: true}}},
			}
		}},
	}
	for _, c := range cases {
		for _, n := range []int{1, 2} { // the first byte of the rune, or its first two
			t.Run(fmt.Sprintf("%s %d byte(s)", c.name, n), func(t *testing.T) {
				// What the delta says before the rune, per kind; the part's
				// end then carries the whole of it.
				delta := "a"
				if c.name == "tool input" {
					delta = `{"a":"`
				} else if c.name == "cut tool input" {
					delta = `{"city":"M`
				}
				events := append([]fantasy.Event{{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}}}, c.scale(delta+euro[:n])...)
				finish := fantasy.FinishStop
				if c.name == "cut tool input" {
					finish = fantasy.FinishLength
				}
				events = append(events, fantasy.Event{Kind: fantasy.EventFinish, Finish: finish})
				wire, again := serverStream(t, events, EncodeOptions{})
				if bytes.Contains(wire, []byte("\uFFFD")) || bytes.Contains(wire, []byte(`\ufffd`)) {
					t.Errorf("a split rune was replaced:\n%s", wire)
				}
				got := gather(t, again)
				switch c.name {
				case "text":
					if got.Message.Parts[0].Text != "a€b" {
						t.Errorf("text: got %q, want %q", got.Message.Parts[0].Text, "a€b")
					}
				case "thinking":
					if got.Message.Parts[0].Reasoning.Text != "a€b" {
						t.Errorf("thinking: got %q, want %q", got.Message.Parts[0].Reasoning.Text, "a€b")
					}
				case "tool input":
					if string(got.Message.Parts[0].ToolCall.Input) != `{"a":"€"}` {
						t.Errorf("input: got %s", got.Message.Parts[0].ToolCall.Input)
					}
				case "cut tool input":
					if call := got.Message.Parts[0].ToolCall; !call.Invalid || string(call.Input) != `"{\"city\":\"M€"` {
						t.Errorf("cut call: got %+v", call)
					}
				}
			})
		}
	}
}

// TestServerStreamForeignParts: a reasoning or provider part another API
// made writes no block, in a stream as in a whole reply, and the client
// sees the same events as with the part absent. What this API made is
// written: redacted thinking alone when it also carries text.
func TestServerStreamForeignParts(t *testing.T) {
	gemini := fantasy.ProducerOf("generatecontent", "gemini-x")
	openai := fantasy.ProducerOf("responses", "gpt-5")
	ours := fantasy.ProducerOf(API, "claude-x")
	keep := []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "answer"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "answer"}},
	}
	cases := []struct {
		name   string
		before []fantasy.Event
	}{
		{"gemini reasoning", []fantasy.Event{
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: gemini}}},
			{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "gemini thinking"},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "gemini thinking", Signature: []byte("Z2VtaW5pLXNpZw=="), Producer: gemini}}},
		}},
		{"openai encrypted reasoning", []fantasy.Event{
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: openai}}},
			{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "summary"},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "summary", Encrypted: []byte("b3BlbmFpLWVuYw=="), Producer: openai}}},
		}},
		{"gemini provider block", []fantasy.Event{
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: gemini, Type: "gemini_grounding"}}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: gemini, Type: "gemini_grounding", Data: jsontext.Value(`{"type":"gemini_grounding","x":1}`)}}},
		}},
		// Reasoning with no producer at all is nobody's to replay: as the
		// client converter drops it, the stream writes no block.
		{"producerless reasoning", []fantasy.Event{
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{}}},
			{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "thought"},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "thought"}}},
		}},
		// A provider block of this API that carries nothing, or not an
		// object, is no block.
		{"empty provider block", []fantasy.Event{
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: ours, Type: "future_block"}}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: ours, Type: "future_block"}}},
		}},
		{"non-object provider block", []fantasy.Event{
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: ours, Type: "future_block"}}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: ours, Type: "future_block", Data: jsontext.Value(`[]`)}}},
		}},
	}
	withText := func(events []fantasy.Event) []fantasy.Event {
		out := make([]fantasy.Event, 0, len(events)+len(keep)+2)
		out = append(out, fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}})
		out = append(out, events...)
		for _, ev := range keep {
			if len(events) > 0 {
				ev.Index++ // the text part follows the skipped one
			}
			out = append(out, ev)
		}
		return append(out, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	}
	plain := withText(nil)
	plainWire, plainEvents := serverStream(t, plain, EncodeOptions{})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wire, again := serverStream(t, withText(c.before), EncodeOptions{})
			if bytes.Contains(wire, []byte(`"type":""`)) || bytes.Contains(wire, []byte("gemini")) || bytes.Contains(wire, []byte("thought")) {
				t.Errorf("another API's part reached the wire:\n%s", wire)
			}
			if string(wire) != string(plainWire) {
				t.Errorf("the stream differs from one without the part:\n%s\nwant\n%s", wire, plainWire)
			}
			checkEvents(t, plainEvents, again, true)
		})
	}
	// This API's own unsigned thinking writes no block, since the API
	// rejects it, whether or not its part streamed text: the deltas are
	// held until the part's end and dropped there. (The client converter
	// sends the data alone for redacted thinking that also carries text, and
	// a whole reply does the same, in TestEncodeResponseSkipsParts.)
	wire, again := serverStream(t, []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{})}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{})}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{})}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Signature: []byte("sig")})}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}, EncodeOptions{ID: "msg_1"})
	if got := wireEvents(t, wire); strings.Join(got, " ") != "message_start content_block_start content_block_delta content_block_stop message_delta message_stop" {
		t.Errorf("events %v, want the signed block only", got)
	}
	if !bytes.Contains(wire, []byte(`"delta":{"type":"signature_delta","signature":"sig"}`)) {
		t.Errorf("the signature did not reach the wire:\n%s", wire)
	}
	if parts := gather(t, again).Message.Parts; len(parts) != 1 || parts[0].Reasoning == nil || len(parts[0].Reasoning.Signature) == 0 {
		t.Errorf("parts: %+v", parts)
	}
}

// TestServerStreamFinishedIsSticky: nothing follows message_stop. A
// keepalive, a delta or a part's end that arrive after Finish, and a second
// Finish or a Fail, return an error and write nothing.
func TestServerStreamFinishedIsSticky(t *testing.T) {
	for name, late := range map[string][]fantasy.Event{
		"keepalive":     {{Kind: fantasy.EventKeepalive}},
		"delta":         {{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"}},
		"part end":      {{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "x"}}},
		"part start":    {{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}}},
		"usage":         {{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{OutputTokens: 9}}},
		"start":         {{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "again"}}},
		"finish":        {{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}},
		"finish + ping": {{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}, {Kind: fantasy.EventKeepalive}},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			e := NewStreamEncoder(&out, EncodeOptions{Model: "claude-x"})
			for _, ev := range serverTextEvents {
				if err := e.Event(ev); err != nil {
					t.Fatal(err)
				}
			}
			before := out.String()
			if !strings.HasSuffix(before, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n") {
				t.Fatalf("stream did not end with message_stop:\n%s", before)
			}
			for _, ev := range late {
				if err := e.Event(ev); err == nil {
					t.Errorf("%v after Finish wrote without an error", ev.Kind)
				}
			}
			if err := e.Fail(errors.New("late")); err == nil {
				t.Error("Fail after Finish wrote without an error")
			}
			if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}}); err == nil {
				t.Error("Start after Finish returned no error")
			}
			if out.String() != before {
				t.Errorf("something was written after message_stop:\n%s", out.String()[len(before):])
			}
			if err := e.Flush(); err != nil {
				t.Errorf("Flush after Finish: %v", err)
			}
		})
	}
}

// failOn is a writer that fails, once, the write holding substr.
type failOn struct {
	bytes.Buffer
	substr string
	failed bool
}

func (w *failOn) Write(b []byte) (int, error) {
	if !w.failed && bytes.Contains(b, []byte(w.substr)) {
		w.failed = true
		return 0, io.ErrClosedPipe
	}
	return w.Buffer.Write(b)
}

// TestServerStreamFinishFailedWrite: Finish ends the stream even when
// writing message_delta fails. Left open, a retried Finish or a Fail would
// write a second ending after a partial one.
func TestServerStreamFinishFailedWrite(t *testing.T) {
	w := &failOn{substr: EventMessageDelta}
	e := NewStreamEncoder(w, EncodeOptions{})
	last := len(serverTextEvents) - 1
	for _, ev := range serverTextEvents[:last] {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Event(serverTextEvents[last]); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Finish: %v, want the write's error", err)
	}
	before := w.String()
	for name, f := range map[string]func() error{
		"finish": func() error { return e.Event(serverTextEvents[last]) },
		"fail":   func() error { return e.Fail(errors.New("x")) },
		"event":  func() error { return e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}) },
	} {
		if err := f(); err == nil {
			t.Errorf("%s after a failed Finish returned nil", name)
		}
	}
	if w.String() != before {
		t.Errorf("written after the failed Finish: %s", w.String()[len(before):])
	}
}

// TestStreamWriteFailureState: after a failed write the stream answers that
// it failed, as its state says, not the write's own error again: the state is
// read after the event, not before it.
func TestStreamWriteFailureState(t *testing.T) {
	e := NewStreamEncoder(failingWriter{err: io.ErrClosedPipe}, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}}); err != nil {
		t.Fatal(err)
	}
	ev := fantasy.Event{Kind: fantasy.EventTextDelta, Delta: "x"}
	if err := e.Event(ev); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write error %v", err)
	}
	if err := e.Event(ev); !errors.Is(err, servercodec.ErrStreamFailed) {
		t.Errorf("after a failed write: %v", err)
	}
}
