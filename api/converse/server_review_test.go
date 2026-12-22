package converse

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/eventstream"
)

// The review's regressions for the server-direction codec: the stream
// contract (a part ends once, deltas only between its start and end, an
// invalid event is sticky), the request decoder's null and empty-object
// handling, and the canceled exception name.

func reviewStart() fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}
}

func reviewTextPart(i int, text string) []fantasy.Event {
	return []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: i, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: i, Delta: text},
		{Kind: fantasy.EventPartEnd, Index: i, Part: &fantasy.Part{Kind: fantasy.PartText, Text: text}},
	}
}

func reviewReasoningPart(i int, text, sig string) []fantasy.Event {
	return []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: i, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
		{Kind: fantasy.EventReasoningDelta, Index: i, Delta: text},
		{Kind: fantasy.EventPartEnd, Index: i, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: text, Signature: []byte(sig), Producer: fantasy.ProducerOf(API, "m")}}},
	}
}

func reviewToolPart(i int, id, name, input string, invalid bool) []fantasy.Event {
	return []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: i, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: name}}},
		{Kind: fantasy.EventToolInputDelta, Index: i, Delta: input},
		{Kind: fantasy.EventPartEnd, Index: i, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: name, Input: []byte(input), Invalid: invalid}}},
	}
}

// reviewInvalid reports whether err is the encoder's invalid-event error.
func reviewInvalid(t *testing.T, what string, err error) {
	t.Helper()
	fe, ok := err.(*fantasy.Error)
	if err == nil || !ok || fe.Kind != fantasy.ErrInvalidRequest {
		t.Fatalf("%s: got %v, want ErrInvalidRequest", what, err)
	}
}

// reviewSticky checks that an invalid event ended the stream: every event is
// refused, and only Fail still writes (the exception).
func reviewSticky(t *testing.T, e testEncoder, cause error) {
	t.Helper()
	if _, err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err == nil {
		t.Error("EventStart after an invalid event succeeded")
	}
	if _, err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"}); err == nil {
		t.Error("Event after an invalid event succeeded")
	}
	if _, err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err == nil {
		t.Error("EventFinish after an invalid event succeeded")
	}
	se, err := e.Fail(cause)
	if err != nil || se.Payload == nil {
		t.Fatalf("Fail after an invalid event: %s %v", se.Payload, err)
	}
	if _, err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"}); err == nil {
		t.Error("Event after Fail succeeded")
	}
}

// TestStreamPartEndTwiceRefused: a part ends once. A second PartEnd used to
// be accepted; for reasoning it opened a second wire block and re-emitted
// the signature, so the client read two reasoning parts.
func TestStreamPartEndTwiceRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		evs   []fantasy.Event
		parts int // parts the first pass writes
	}{
		{"text", reviewTextPart(0, "hi"), 1},
		{"reasoning", reviewReasoningPart(0, "think", "c2ln"), 1},
		{"toolcall", reviewToolPart(0, "t", "f", `{"a":1}`, false), 1},
		{"provider", []fantasy.Event{
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: fantasy.ProducerOf(API, "m"), Type: "x"}}},
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEncoder()
			first := append([]fantasy.Event{reviewStart()}, tc.evs...)
			encodeEvents(t, e, first)
			last := tc.evs[len(tc.evs)-1]
			ps, err := e.Event(last) // end the same part again
			if err == nil {
				t.Fatalf("second PartEnd was accepted (%d events: %v)", len(ps), ps)
			}
			reviewInvalid(t, "second PartEnd", err)
			reviewSticky(t, e, err)
			// The first pass alone reads back as the parts it wrote.
			out := encodeEvents(t, newTestEncoder(), append(first, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}))
			if g := gather(t, readBack(t, out, "m")); len(g.Message.Parts) != tc.parts {
				t.Errorf("read back %d parts, want %d: %+v", len(g.Message.Parts), tc.parts, g.Message.Parts)
			}
		})
	}
}

// TestStreamDeltaAfterPartEndRefused: a delta belongs between its part's
// start and end. After the end, text used to re-open a block at a new index,
// tool input was emitted at a new index, and reasoning was re-buffered.
func TestStreamDeltaAfterPartEndRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		evs   []fantasy.Event
		delta fantasy.Event
	}{
		{"text", reviewTextPart(0, "hi"), fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "more"}},
		{"reasoning", reviewReasoningPart(0, "think", "c2ln"), fantasy.Event{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "more"}},
		{"toolcall", reviewToolPart(0, "t", "f", `{"a":1}`, false), fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: `x`}},
		{"unstarted", nil, fantasy.Event{Kind: fantasy.EventTextDelta, Index: 3, Delta: "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEncoder()
			first := append([]fantasy.Event{reviewStart()}, tc.evs...)
			encodeEvents(t, e, first)
			ps, err := e.Event(tc.delta)
			if err == nil {
				t.Fatalf("delta after PartEnd was accepted (%d events: %v)", len(ps), ps)
			}
			reviewInvalid(t, "delta after PartEnd", err)
			reviewSticky(t, e, err)
			out := encodeEvents(t, newTestEncoder(), append(first, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}))
			if g := gather(t, readBack(t, out, "m")); len(g.Message.Parts) != len(tc.evs)/3 {
				t.Errorf("read back %d parts: %+v", len(g.Message.Parts), g.Message.Parts)
			}
		})
	}
}

// TestStreamPartStartTwiceSticky: a second PartStart on one index is an
// invalid event, and it ends the stream.
func TestStreamPartStartTwiceSticky(t *testing.T) {
	e := newTestEncoder()
	encodeEvents(t, e, []fantasy.Event{
		reviewStart(),
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
	})
	_, err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}})
	reviewInvalid(t, "part started twice", err)
	reviewSticky(t, e, err)
}

// TestStreamInvalidEmptyObjectCall: an Invalid call whose partial arguments
// are exactly {} still sends them once, so the client reads back the partial
// input rather than an empty one.
func TestStreamInvalidEmptyObjectCall(t *testing.T) {
	e := newTestEncoder()
	out := encodeEvents(t, e, []fantasy.Event{
		reviewStart(),
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f"}}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "t", Name: "f", Input: []byte(`"{}"`), Invalid: true}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	})
	var deltas int
	for _, se := range out {
		if se.Type == EventContentBlockDelta {
			deltas++
			if string(se.Payload) != `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{}"}}}` {
				t.Errorf("partial input delta: %s", se.Payload)
			}
		}
	}
	if deltas != 1 {
		t.Errorf("partial arguments sent %d times, want once", deltas)
	}
	call := gather(t, readBack(t, out, "m")).Message.ToolCalls()[0]
	if !call.Invalid || string(call.Input) != `"{}"` {
		t.Errorf("Invalid {} partial arguments lost: input=%s invalid=%v", call.Input, call.Invalid)
	}
}

// TestStreamCutAndCompleteToolCalls: complete and cut calls go out in any
// order. A client marks a call cut when max_tokens directly follows its
// contentBlockStop, so there the encoder puts an empty delta of a cut call
// between the two.
func TestStreamCutAndCompleteToolCalls(t *testing.T) {
	start := func(i int) fantasy.Event {
		return fantasy.Event{Kind: fantasy.EventPartStart, Index: i, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: fmt.Sprint("t", i), Name: "f"}}}
	}
	end := func(i int, cut bool) fantasy.Event {
		tc := &fantasy.ToolCall{ID: fmt.Sprint("t", i), Name: "f", Input: []byte(`{"b":2}`)}
		if cut {
			tc.Input, tc.Invalid = []byte(`"{\"a\":"`), true
		}
		return fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: tc}}
	}
	const whole, cut = false, true
	for _, tc := range []struct {
		name   string
		events []fantasy.Event
		calls  []bool // Invalid of each call read back
	}{
		{"complete then cut", []fantasy.Event{start(0), end(0, whole), start(1), end(1, cut)}, []bool{whole, cut}},
		{"two complete then cut", []fantasy.Event{start(0), end(0, whole), start(1), end(1, whole), start(2), end(2, cut)}, []bool{whole, whole, cut}},
		{"interleaved, cut ends last", []fantasy.Event{start(0), start(1), end(0, whole), end(1, cut)}, []bool{whole, cut}},
		{"interleaved, cut started first", []fantasy.Event{start(0), start(1), end(1, whole), end(0, cut)}, []bool{cut, whole}},
		{"complete calls then interleaved", []fantasy.Event{start(0), end(0, whole), start(1), end(1, whole), start(2), start(3), end(2, whole), end(3, cut)}, []bool{whole, whole, whole, cut}},
		{"cut then complete", []fantasy.Event{start(0), end(0, cut), start(1), end(1, whole)}, []bool{cut, whole}},
		{"cut then interleaved complete", []fantasy.Event{start(0), start(1), end(0, cut), end(1, whole)}, []bool{cut, whole}},
		{"complete between cuts", []fantasy.Event{start(0), start(1), start(2), end(0, cut), end(1, whole), end(2, cut)}, []bool{cut, whole, cut}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEncoder()
			out := encodeEvents(t, e, append([]fantasy.Event{reviewStart()}, tc.events...))
			out = append(out, encodeEvents(t, e, []fantasy.Event{{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls}})...)
			resp := gather(t, readBack(t, out, "m"))
			calls := resp.Message.ToolCalls()
			if len(calls) != len(tc.calls) || resp.Finish != fantasy.FinishLength {
				t.Fatalf("read back %+v, finish %v", calls, resp.Finish)
			}
			for i, c := range calls {
				want := `{"b":2}`
				if tc.calls[i] {
					want = `"{\"a\":"`
				}
				if c.Invalid != tc.calls[i] || string(c.Input) != want {
					t.Errorf("call %d: %s invalid=%v, want %s", i, c.Input, c.Invalid, want)
				}
			}
		})
	}
}

// TestDecodeNullFamilyFields: a null in a derived family field is an absent
// option, not a zero one (top_k used to become 0) and not a rejection.
func TestDecodeNullFamilyFields(t *testing.T) {
	for _, tc := range []struct {
		name, model, body string
		check             func(*testing.T, *fantasy.Request)
		absent            string
	}{
		{"claude top_k null", claude, baseBody + `,"additionalModelRequestFields":{"top_k":null}}`,
			func(t *testing.T, r *fantasy.Request) {
				if r.TopK != nil {
					t.Errorf("top_k null set TopK=%d", *r.TopK)
				}
			}, `"top_k"`},
		{"nova topK null", "us.amazon.nova-lite-v1:0", baseBody + `,"additionalModelRequestFields":{"inferenceConfig":{"topK":null}}}`,
			func(t *testing.T, r *fantasy.Request) {
				if r.TopK != nil {
					t.Errorf("topK null set TopK=%d", *r.TopK)
				}
			}, `"topK"`},
		{"thinking disabled budget null", claude, baseBody + `,"additionalModelRequestFields":{"thinking":{"type":"disabled","budget_tokens":null}}}`,
			func(t *testing.T, r *fantasy.Request) {
				if r.Reasoning == nil || r.Reasoning.Effort != fantasy.EffortNone || r.Reasoning.Budget != 0 {
					t.Errorf("disabled thinking with null budget: %+v", r.Reasoning)
				}
			}, `"budget_tokens"`},
		{"reasoning_effort null", gptOSS, baseBody + `,"additionalModelRequestFields":{"reasoning_effort":null}}`,
			func(t *testing.T, r *fantasy.Request) {
				if r.Reasoning != nil {
					t.Errorf("reasoning_effort null set %+v", r.Reasoning)
				}
			}, `"reasoning_effort"`},
		{"maxReasoningEffort null", nova2, baseBody + `,"additionalModelRequestFields":{"reasoningConfig":{"type":"enabled","maxReasoningEffort":null}}}`,
			func(t *testing.T, r *fantasy.Request) {
				if r.Reasoning != nil {
					t.Errorf("maxReasoningEffort null set %+v", r.Reasoning)
				}
			}, `"maxReasoningEffort"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := decode(t, tc.model, tc.body)
			tc.check(t, req)
			wire := fixedPoint(t, tc.model, tc.body)
			if strings.Contains(string(wire), tc.absent) {
				t.Errorf("null option written back: %s", wire)
			}
		})
	}
	// An enabled thinking with a null budget still has no budget.
	checkInvalidFor(t, claude, baseBody+`,"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":null}}}`, "budget_tokens")
}

// TestDecodeToolChoiceEmptyObjectSpacing: auto and any are members whose
// presence is the value; an empty object with whitespace inside is still
// empty (the check used to be byte-length based).
func TestDecodeToolChoiceEmptyObjectSpacing(t *testing.T) {
	tools := `"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{"type":"object"}}}}]`
	for _, model := range []string{claude, "us.amazon.nova-lite-v1:0", "mistral.mistral-large-2407-v1:0"} {
		body := baseBody + "," + tools + `,"toolChoice":{"any":{ }}}}`
		req := decode(t, model, body)
		if req.ToolChoice.Mode != fantasy.ToolRequired {
			t.Errorf("%s: toolChoice any with spacing: %+v", model, req.ToolChoice)
		}
		fixedPoint(t, model, body)
	}
	body := baseBody + "," + tools + `,"toolChoice":{"auto":{ }}}}`
	if req := decode(t, claude, body); req.ToolChoice.Mode != fantasy.ToolAuto {
		t.Errorf("toolChoice auto with spacing: %+v", req.ToolChoice)
	}
	// A member inside is still not the empty object.
	checkInvalidFor(t, claude, baseBody+","+tools+`,"toolChoice":{"any":{"x":1}}}}`, "toolChoice.any")
	checkInvalidFor(t, claude, baseBody+","+tools+`,"toolChoice":{"any":null}}}`, "toolChoice")
}

// TestDecodeImageEmptyFormatParam: an empty image format is rejected at the
// block's format, not later at "messages" by the converter.
func TestDecodeImageEmptyFormatParam(t *testing.T) {
	body := `{"messages":[{"role":"user","content":[{"image":{"format":"","source":{"bytes":"YQ=="}}}]}]}`
	fe := checkInvalidFor(t, claude, body, "messages[0].content[0].format")
	if fe.Param != "messages[0].content[0].format" {
		t.Errorf("param %q, want messages[0].content[0].format", fe.Param)
	}
}

// TestEncodeErrorCanceledException: cancellation keeps its own exception
// name, so the Bedrock classifier reads it back as ErrCanceled, which is
// never retried. A deadline stays a timeout.
func TestEncodeErrorCanceledException(t *testing.T) {
	status, _, body := EncodeError(&fantasy.Error{Kind: fantasy.ErrCanceled, Message: "caller went away"})
	if status != 499 || string(body) != `{"message":"request canceled","__type":"OperationCanceledException"}` {
		t.Fatalf("EncodeError(ErrCanceled) = %d %s", status, body)
	}
	status, _, body = EncodeError(context.Canceled)
	if status != 499 || !strings.Contains(string(body), `"__type":"OperationCanceledException"`) {
		t.Fatalf("EncodeError(context.Canceled) = %d %s", status, body)
	}
	status, _, body = EncodeError(context.DeadlineExceeded)
	if status != 408 || !strings.Contains(string(body), `"__type":"ModelTimeoutException"`) {
		t.Fatalf("EncodeError(context.DeadlineExceeded) = %d %s", status, body)
	}
	e := newTestEncoder()
	if _, err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	se, err := e.Fail(&fantasy.Error{Kind: fantasy.ErrCanceled, Message: "boom"})
	if err != nil || se.Type != "operationCanceledException" || !se.Exception || !strings.Contains(string(se.Payload), `"__type":"OperationCanceledException"`) {
		t.Fatalf("Fail(ErrCanceled) = %s %s %v", se.Type, se.Payload, err)
	}
}

// TestStreamRuneCutAtPartEnd: half a rune that ends a part's whole text goes
// out with it, before the block stops: nothing can follow that.
func TestStreamRuneCutAtPartEnd(t *testing.T) {
	text := fantasy.TextPart("ab\xe2\x82")
	e := newTestEncoder()
	out := encodeEvents(t, e, []fantasy.Event{
		reviewStart(),
		{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Delta: "a"},
		{Kind: fantasy.EventPartEnd, Part: &text},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	})
	var types []string
	for _, se := range out {
		types = append(types, se.Type)
	}
	if got := strings.Join(types, " "); got != "messageStart contentBlockDelta contentBlockDelta contentBlockStop messageStop metadata" {
		t.Errorf("events %s", got)
	}
	if got := gather(t, readBack(t, out, "m")).Text(); got != "ab\ufffd\ufffd" {
		t.Errorf("text %q", got)
	}
}

// TestStreamOversizedMessageSticky: a delta over the eventstream's message
// limit is not written, so no reply may finish without it.
func TestStreamOversizedMessageSticky(t *testing.T) {
	e := newTestEncoder()
	encodeEvents(t, e, []fantasy.Event{reviewStart(), {Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}}})
	ps, err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Delta: strings.Repeat("x", eventstream.MaxMessage)})
	if err == nil || len(ps) != 0 {
		t.Fatalf("wrote %d messages, error %v", len(ps), err)
	}
	reviewSticky(t, e, err)
}
