package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/servercodec"
)

// serverTextEvents is a minimal text reply as a model's stream reports it.
var serverTextEvents = []fantasy.Event{
	{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_1", Model: "gpt-x"}},
	{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
	{Kind: fantasy.EventTextDelta, Index: 0, Delta: "Hel"},
	{Kind: fantasy.EventTextDelta, Index: 0, Delta: "lo"},
	{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "Hello"}},
	{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 110, CacheReadTokens: 100, OutputTokens: 2}},
	{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
}

func TestServerStreamText(t *testing.T) {
	wire, again := encodeEvents(t, serverTextEvents, EncodeOptions{})
	want := []string{
		EventCreated, EventInProgress,
		EventItemAdded, EventContentPartAdded, EventTextDelta, EventTextDelta, EventTextDone, EventContentPartDone, EventItemDone,
		EventCompleted,
	}
	if got := wireEvents(t, wire); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("events %v, want %v", got, want)
	}
	for _, s := range []string{
		`"type":"response.created"`, `"id":"resp_1"`, `"model":"gpt-x"`, `"status":"in_progress"`,
		`"output_index":0`, `"content_index":0`, `"delta":"Hel"`, `"delta":"lo"`,
		`"text":"Hello"`, `"role":"assistant"`, `"status":"completed"`,
		`"input_tokens":110`, `"cached_tokens":100`, `"output_tokens":2`, `"total_tokens":112`,
	} {
		if !bytes.Contains(wire, []byte(s)) {
			t.Errorf("stream lacks %s:\n%s", s, wire)
		}
	}
	// sequence_number counts every event from 0.
	for i, name := range want {
		if !bytes.Contains(wire, []byte(`"type":"`+name+`","sequence_number":`+strconv.Itoa(i))) {
			t.Errorf("event %d (%s) has the wrong sequence number:\n%s", i, name, wire)
		}
	}
	checkEvents(t, serverTextEvents, again, true)
}

func TestServerStreamReasoningAndParallelCalls(t *testing.T) {
	producer := fantasy.ProducerOf(API, "gpt-x")
	callA := &fantasy.ToolCall{ID: "call_a", ItemID: "fc_a", Name: "get_weather", Input: jsontext.Value(`{"city":"Paris"}`)}
	callB := &fantasy.ToolCall{ID: "call_b", ItemID: "fc_b", Name: "get_time", Input: jsontext.Value(`{}`)}
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_2", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer}}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "let me "},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "think"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer, ID: "rs_1", Text: "let me think", Encrypted: []byte("ZW5j")}}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_a", ItemID: "fc_a", Name: "get_weather"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `{"city":`},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `"Paris"}`},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: callA}},
		// The second call's whole input arrives with its part, no deltas.
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: callB}},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: callB}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	wire, again := encodeEvents(t, events, EncodeOptions{})
	for _, s := range []string{
		`"type":"reasoning"`, `"id":"rs_1"`, `"encrypted_content":"ZW5j"`,
		`"type":"summary_text"`, `"delta":"let me "`, `"delta":"think"`, `"text":"let me think"`,
		`"call_id":"call_a"`, `"name":"get_weather"`, `"delta":"{\"city\":"`, `"delta":"\"Paris\"}"`,
		`"call_id":"call_b"`, `"arguments":"{}"`,
	} {
		if !bytes.Contains(wire, []byte(s)) {
			t.Errorf("stream lacks %s:\n%s", s, wire)
		}
	}
	// Each call's arguments are streamed once: the done event repeats them,
	// but no delta duplicates the part-end remainder.
	if bytes.Count(wire, []byte(`"delta":"\"Paris\"}"`)) != 1 {
		t.Errorf("argument remainder duplicated:\n%s", wire)
	}
	checkEvents(t, events, again, false)
	// The reasoning item replays: its encrypted content and id survive a
	// DecodeRequest of a request carrying it.
	req, err := decodeReq([]byte(`{"model":"gpt-x","input":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"let me think"}],"encrypted_content":"ZW5j"}],"store":false}`))
	if err != nil {
		t.Fatalf("reasoning replay rejected: %v", err)
	}
	r := req.Messages[0].Parts[0].Reasoning
	if r.ID != "rs_1" || string(r.Encrypted) != "ZW5j" || r.Text != "let me think" {
		t.Errorf("reasoning replay: %+v", r)
	}
}

func TestServerStreamInvalidToolCall(t *testing.T) {
	partial := `{"text":"every number`
	quoted := jsontext.Value(fmt.Sprintf("%q", partial)) // the partial text as a JSON string
	for _, withDeltas := range []bool{true, false} {
		events := []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_3", Model: "gpt-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_cut", Name: "save"}}},
		}
		if withDeltas {
			events = append(events, fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: partial})
		}
		events = append(events,
			fantasy.Event{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_cut", Name: "save", Input: quoted, Invalid: true}}},
			// A cut call forces max_output_tokens whatever the finish says.
			fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		)
		wire, again := encodeEvents(t, events, EncodeOptions{})
		if !bytes.Contains(wire, []byte(`"status":"incomplete"`)) || !bytes.Contains(wire, []byte(`"reason":"max_output_tokens"`)) {
			t.Errorf("cut call not reported incomplete (withDeltas=%v):\n%s", withDeltas, wire)
		}
		if !bytes.Contains(wire, []byte(`"arguments":"{\"text\":\"every number"`)) {
			t.Errorf("partial arguments missing (withDeltas=%v):\n%s", withDeltas, wire)
		}
		// The partial arguments go out once as a delta (when streamed) and
		// once in the done item; never twice as deltas.
		if withDeltas && bytes.Count(wire, []byte(`"delta":"{\"text\":\"every number"`)) != 1 {
			t.Errorf("partial arguments streamed more than once:\n%s", wire)
		}
		got := gather(t, again)
		if got.Finish != fantasy.FinishLength {
			t.Errorf("finish %v, want length", got.Finish)
		}
		calls := got.Message.ToolCalls()
		if len(calls) != 1 || !calls[0].Invalid || string(calls[0].Input) != string(quoted) {
			t.Errorf("cut call did not survive: %+v", calls)
		}
	}
}

func TestServerStreamSplitUTF8(t *testing.T) {
	const emoji = "😀"
	producer := fantasy.ProducerOf(API, "gpt-x")
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_4", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "a" + emoji[:1]},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: emoji[1:] + "b"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "a" + emoji + "b"}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer}}},
		{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: emoji[:2]},
		{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: emoji[2:]},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer, Text: emoji}}},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f"}}},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"emoji":"` + emoji[:1]},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: emoji[1:] + `"}`},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f", Input: jsontext.Value(`{"emoji":"` + emoji + `"}`)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	wire, again := encodeEvents(t, events, EncodeOptions{})
	for _, s := range []string{`"delta":"a"`, `"delta":"` + emoji + `b"`, `"delta":"` + emoji + `"}`, `"text":"a` + emoji + `b"`} {
		if !bytes.Contains(wire, []byte(s)) {
			t.Errorf("stream lacks %s:\n%s", s, wire)
		}
	}
	// A partial rune is held, never replaced, and never sent twice.
	if bytes.Contains(wire, []byte("\uFFFD")) || bytes.Contains(wire, []byte(`\ufffd`)) {
		t.Errorf("a split rune was replaced:\n%s", wire)
	}
	checkEvents(t, events, again, false)
}

// TestServerStreamInterleavedSplitUTF8: two parts stream at once, each
// with a rune cut across two of its deltas. Each part carries its own
// tail, so the interleaving completes both runes: one part's held bytes are
// neither clobbered nor flushed as U+FFFD by the other part's delta.
func TestServerStreamInterleavedSplitUTF8(t *testing.T) {
	const emoji = "😀" // F0 9F 98 80
	const euro = "€"  // E2 82 AC
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_6", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", ItemID: "fc_t", Name: "f"}}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x" + emoji[:2]},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `{"v":"y` + euro[:1]},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: emoji[2:] + "z"},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: euro[1:] + `"}`},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "x" + emoji + "z"}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", ItemID: "fc_t", Name: "f", Input: jsontext.Value(`{"v":"y` + euro + `"}`)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	wire, again := encodeEvents(t, events, EncodeOptions{})
	if bytes.Contains(wire, []byte("\uFFFD")) || bytes.Contains(wire, []byte(`\ufffd`)) {
		t.Errorf("an interleaved split rune was replaced:\n%s", wire)
	}
	checkEvents(t, events, again, false)
	g := gather(t, again)
	if g.Text() != "x"+emoji+"z" {
		t.Errorf("text %q, want %q", g.Text(), "x"+emoji+"z")
	}
	if calls := g.Message.ToolCalls(); len(calls) != 1 || string(calls[0].Input) != `{"v":"y`+euro+`"}` {
		t.Errorf("calls %+v", calls)
	}
}

func TestServerStreamReasoningOnlyAndEmpty(t *testing.T) {
	producer := fantasy.ProducerOf(API, "gpt-x")
	for _, events := range [][]fantasy.Event{
		// Reasoning-only output.
		{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_5", Model: "gpt-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer}}},
			{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "only"},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer, Text: "only"}}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		},
		// Empty output: no parts at all.
		{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_6", Model: "gpt-x"}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		},
		// An empty text part still reports an (empty) message item.
		{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_7", Model: "gpt-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		},
	} {
		_, again := encodeEvents(t, events, EncodeOptions{})
		checkEvents(t, events, again, false)
	}
}

func TestServerStreamRefusal(t *testing.T) {
	// A refusal is a content-filter finish: the response stops incomplete
	// with reason content_filter, which the client reads back as a filter.
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_8", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "I can't"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "I can't"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishContentFilter},
	}
	wire, again := encodeEvents(t, events, EncodeOptions{})
	if !bytes.Contains(wire, []byte(`"type":"response.incomplete"`)) || !bytes.Contains(wire, []byte(`"reason":"content_filter"`)) {
		t.Errorf("refusal not reported as content_filter:\n%s", wire)
	}
	if got := gather(t, again); got.Finish != fantasy.FinishContentFilter {
		t.Errorf("finish %v, want content filter", got.Finish)
	}
	checkEvents(t, events, again, false)
	// A content-filter finish the API reported as completed stays completed;
	// the client then reads a normal stop, not a filter.
	events[len(events)-1] = fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishContentFilter, Info: &fantasy.ResponseInfo{FinishRaw: "completed"}}
	wire, again = encodeEvents(t, events, EncodeOptions{})
	if !bytes.Contains(wire, []byte(`"type":"response.completed"`)) {
		t.Errorf("completed content filter became incomplete:\n%s", wire)
	}
	if got := gather(t, again); got.Finish != fantasy.FinishStop {
		t.Errorf("completed content filter read back as %v, want stop", got.Finish)
	}
}

func TestServerStreamFail(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{})
	if err := e.Event(serverTextEvents[0]); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(serverTextEvents[1]); err != nil {
		t.Fatal(err)
	}
	if err := e.Fail(&fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "Overloaded"}); err != nil {
		t.Fatal(err)
	}
	wire := out.String()
	if !strings.Contains(wire, `"type":"response.failed"`) || !strings.Contains(wire, `"message":"overloaded error"`) || strings.Contains(wire, "response.completed") {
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
		t.Errorf("something was written after the failed event:\n%s", out.String())
	}
	// The client reports the error and no finish.
	var got []fantasy.Event
	for ev, err := range serverClient([]byte(wire), true).Stream(t.Context(), &fantasy.Request{Model: "gpt-x"}) {
		if err != nil {
			if fantasy.KindOf(err) != fantasy.ErrOverloaded {
				t.Errorf("client error kind %v, want overloaded", fantasy.KindOf(err))
			}
			break
		}
		got = append(got, ev)
	}
	for _, ev := range got {
		if ev.Kind == fantasy.EventFinish {
			t.Errorf("finish after a failed stream")
		}
	}
	// An error before any output still opens the response, then fails.
	out.Reset()
	e = NewStreamEncoder(&out, EncodeOptions{})
	if err := e.Fail(errors.New("dial tcp 10.0.0.1: secret")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "10.0.0.1") || !strings.Contains(out.String(), "upstream request failed") {
		t.Errorf("internal error text leaked:\n%s", out.String())
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestServerStreamDisconnect(t *testing.T) {
	// The Responses encoder writes response.created eagerly, so a closed
	// connection surfaces at Start.
	e := NewStreamEncoder(failingWriter{err: io.ErrClosedPipe}, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "gpt-x"}}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Start on a closed connection: %v", err)
	}
	// The failure is sticky: later calls do not retry the writer.
	for _, ev := range []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	} {
		if err := e.Event(ev); !errors.Is(err, servercodec.ErrStreamFailed) {
			t.Errorf("%v after a failed write: %v", ev.Kind, err)
		}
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
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "gpt-x"}}); err != nil {
		t.Fatal(err)
	}
	if w.flushes != 2 { // response.created and response.in_progress
		t.Fatalf("Start flushed %d times, want 2", w.flushes)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	if w.flushes != 3 { // + response.completed
		t.Fatalf("three events flushed %d times:\n%s", w.flushes, w.String())
	}
	if err := e.Flush(); err != nil {
		t.Fatal(err)
	}
	if w.flushes != 4 {
		t.Errorf("Flush did not reach the writer: %d", w.flushes)
	}
}

func TestServerStreamKeepaliveNoUsage(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_9", Model: "gpt-x"}},
		{Kind: fantasy.EventKeepalive},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	wire, again := encodeEvents(t, events, EncodeOptions{})
	if !bytes.Contains(wire, []byte(": keepalive")) {
		t.Errorf("keepalive not written as a comment:\n%s", wire)
	}
	// A reply with no usage reported carries none.
	if bytes.Contains(wire, []byte(`"usage"`)) {
		t.Errorf("usage written though none was reported:\n%s", wire)
	}
	checkEvents(t, events, again, false)
}

func TestServerStreamRejectsBadEvents(t *testing.T) {
	for name, ev := range map[string]fantasy.Event{
		"start without info": {Kind: fantasy.EventStart},
		"delta before part":  {Kind: fantasy.EventTextDelta, Index: 1, Delta: "x"},
		"end without part":   {Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		"tool without call":  {Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall}},
		"provider without data": {Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider,
			Provider: &fantasy.ProviderBlock{Producer: fantasy.ProducerOf(API, "gpt-x"), Type: "web_search_call"}}},
		"unknown part kind": {Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartKind(99)}},
	} {
		e := NewStreamEncoder(io.Discard, EncodeOptions{})
		if err := e.Event(ev); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A part started twice is rejected.
	e := NewStreamEncoder(io.Discard, EncodeOptions{})
	p := &fantasy.Part{Kind: fantasy.PartText}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: p}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: p}); err == nil {
		t.Errorf("part started twice accepted")
	}
}

// TestServerStreamForeignProvider: a provider part another API made is
// skipped by default, without an output item: the output indexes stay dense
// and the stream finishes. With RejectForeignProvider it is refused.
func TestServerStreamForeignProvider(t *testing.T) {
	foreign := &fantasy.ProviderBlock{
		Producer: fantasy.ProducerOf("messages", "claude-x"),
		Type:     "web_search_tool_result",
		Data:     jsontext.Value(`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]}`),
	}
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_f", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: foreign}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: foreign}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: "hi"},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "hi"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	// RejectForeignProvider: the foreign provider part fails the stream.
	e := NewStreamEncoder(io.Discard, EncodeOptions{RejectForeignProvider: true})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_f", Model: "gpt-x"}}); err != nil {
		t.Fatal(err)
	}
	err := e.Event(events[1])
	if err == nil || fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Fatalf("RejectForeignProvider: foreign provider error = %v, want ErrInvalidRequest", err)
	}
	// Default: skipped, no item, output index stays dense.
	wire, again := encodeEvents(t, events, EncodeOptions{})
	if bytes.Contains(wire, []byte("web_search_tool_result")) || bytes.Contains(wire, []byte("srvtoolu_1")) {
		t.Errorf("foreign provider item written:\n%s", wire)
	}
	want := []string{
		EventCreated, EventInProgress,
		EventItemAdded, EventContentPartAdded, EventTextDelta, EventTextDone, EventContentPartDone, EventItemDone,
		EventCompleted,
	}
	if got := wireEvents(t, wire); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("events %v, want %v", got, want)
	}
	if !bytes.Contains(wire, []byte(`"output_index":0`)) || bytes.Contains(wire, []byte(`"output_index":1`)) {
		t.Errorf("the skipped part consumed an output index:\n%s", wire)
	}
	r := gather(t, again)
	if r.Text() != "hi" || len(r.Message.Parts) != 1 {
		t.Errorf("client read %+v", r)
	}
}

// TestServerStreamKeepaliveBeforeStart: a keepalive before Start writes
// nothing, so a gateway can still fail over before response.created; once
// Start has run it is written as an SSE comment.
func TestServerStreamKeepaliveBeforeStart(t *testing.T) {
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{Model: "gpt-x"})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("keepalive before Start wrote:\n%s", out.String())
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_k"}}); err != nil {
		t.Fatal(err)
	}
	before := out.Len()
	if err := e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String()[before:], ": keepalive") {
		t.Fatalf("keepalive after Start not written:\n%s", out.String()[before:])
	}
}

// errFlushWriter flushes with an error result, which sse.Writer does not
// call: the encoder has to.
type errFlushWriter struct {
	bytes.Buffer
	flushes int
	err     error
}

func (w *errFlushWriter) Flush() error { w.flushes++; return w.err }

// TestServerStreamKeepaliveFlushed: a keepalive left in a buffer keeps no
// connection alive.
func TestServerStreamKeepaliveFlushed(t *testing.T) {
	w := new(errFlushWriter)
	e := NewStreamEncoder(w, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	before := w.flushes
	if err := e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}); err != nil {
		t.Fatal(err)
	}
	if w.flushes != before+1 {
		t.Errorf("keepalive flushed %d times, want 1", w.flushes-before)
	}
	w.err = io.ErrClosedPipe
	if err := e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("failed flush of a keepalive: %v", err)
	}
}

// TestServerStreamInvalidUTF8NotResent: invalid bytes go out as U+FFFD,
// longer than what they replace. Counting the raw bytes made the part's end
// resend the tail of what the deltas had already sent.
func TestServerStreamInvalidUTF8NotResent(t *testing.T) {
	const raw, want = "{\"a\":\"x\xff\xfey\"}", "{\"a\":\"x\ufffd\ufffdy\"}"
	for name, tc := range map[string]struct {
		start, end fantasy.Part
		kind       fantasy.EventKind
		typ        string
	}{
		"arguments": {
			fantasy.ToolCallPart(fantasy.ToolCall{ID: "c", Name: "f"}),
			fantasy.ToolCallPart(fantasy.ToolCall{ID: "c", Name: "f", Input: jsontext.Value(raw)}),
			fantasy.EventToolInputDelta, EventArgumentsDelta,
		},
		"text": {fantasy.Part{Kind: fantasy.PartText}, fantasy.TextPart(raw), fantasy.EventTextDelta, EventTextDelta},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			e := NewStreamEncoder(&out, EncodeOptions{})
			for _, ev := range []fantasy.Event{
				{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
				{Kind: fantasy.EventPartStart, Part: &tc.start},
				{Kind: tc.kind, Delta: raw[:7]},
				{Kind: tc.kind, Delta: raw[7:]},
				{Kind: fantasy.EventPartEnd, Part: &tc.end},
				{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
			} {
				if err := e.Event(ev); err != nil {
					t.Fatal(err)
				}
			}
			var got strings.Builder
			for _, line := range strings.Split(out.String(), "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok || !strings.Contains(data, `"type":"`+tc.typ+`"`) {
					continue
				}
				var ev struct {
					Delta string `json:"delta"`
				}
				if err := json.Unmarshal([]byte(data), &ev); err != nil {
					t.Fatal(err)
				}
				got.WriteString(ev.Delta)
			}
			if got.String() != want {
				t.Errorf("deltas joined to %q, want %q", got.String(), want)
			}
		})
	}
}

// TestStreamWriteFailureState: after a failed write the stream answers that
// it failed, as its state says, not the write's own error again: the state is
// read after the event, not before it.
func TestStreamWriteFailureState(t *testing.T) {
	e := NewStreamEncoder(failingWriter{err: io.ErrClosedPipe}, EncodeOptions{})
	ev := fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}
	if err := e.Event(ev); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write error %v", err)
	}
	if err := e.Event(ev); !errors.Is(err, servercodec.ErrStreamFailed) {
		t.Errorf("after a failed write: %v", err)
	}
}
