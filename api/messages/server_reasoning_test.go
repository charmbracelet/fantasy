package messages

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

// ccGateway answers one chat-completions stream body and pipes the events it
// produces through the Messages server encoder, as a gateway does, then
// reads the result back with the Messages client.
func ccGateway(t *testing.T, sseBody string) (wire []byte, again []fantasy.Event) {
	t.Helper()
	cc := &chatcompletions.Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: funcRT(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sseBody)), Request: r}, nil
	})}}}
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "msg_1"})
	for ev, err := range cc.Stream(t.Context(), &fantasy.Request{Model: "gpt-x", Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if err != nil {
			t.Fatalf("chatcompletions: %v", err)
		}
		if err := e.Event(ev); err != nil {
			t.Fatalf("encoding %+v: %v", ev, err)
		}
	}
	for ev, err := range serverClient(out.Bytes(), true).Stream(t.Context(), &fantasy.Request{Model: "gpt-x"}) {
		if err != nil {
			t.Fatalf("messages client: %v\n%s", err, out.Bytes())
		}
		again = append(again, ev)
	}
	return out.Bytes(), again
}

// TestServerStreamGatewayReasoning: a gateway pipes a chat-completions
// model's reasoning_content through the encoder. The chat-completions
// client starts the reasoning part before its producer is known (its
// PartStart carries no Reasoning) and ends it with reasoning of another API:
// none of it may reach the wire, since the Messages client would read a
// thinking block as this API's own and the next request would fail to
// replay it. The client's events are those of the same stream with the
// reasoning part absent.
func TestServerStreamGatewayReasoning(t *testing.T) {
	chunk := func(delta, finish string) string {
		return fmt.Sprintf(`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":%s,"finish_reason":%s}]}`+"\n\n", delta, finish)
	}
	withReasoning := chunk(`{"role":"assistant","reasoning_content":"openai thought"}`, "null") +
		chunk(`{"content":"answer"}`, "null") +
		chunk(`{}`, `"stop"`) +
		"data: [DONE]\n\n"
	plain := chunk(`{"role":"assistant","content":"answer"}`, "null") +
		chunk(`{}`, `"stop"`) +
		"data: [DONE]\n\n"
	wire, again := ccGateway(t, withReasoning)
	if bytes.Contains(wire, []byte(`"thinking`)) || bytes.Contains(wire, []byte("thinking_delta")) {
		t.Errorf("another API's reasoning reached the wire:\n%s", wire)
	}
	_, plainAgain := ccGateway(t, plain)
	checkEvents(t, plainAgain, again, true)
	// What the Anthropic client sends back on the next turn: the assistant
	// message it read, with each thinking block as it saw it.
	var blocks []string
	for _, p := range gather(t, again).Message.Parts {
		switch p.Kind {
		case fantasy.PartReasoning:
			blocks = append(blocks, fmt.Sprintf(`{"type":"thinking","thinking":%q,"signature":%q}`, p.Reasoning.Text, p.Reasoning.Signature))
		case fantasy.PartText:
			blocks = append(blocks, fmt.Sprintf(`{"type":"text","text":%q}`, p.Text))
		}
	}
	body := fmt.Sprintf(`{"model":"gpt-x","max_tokens":100,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[%s]},{"role":"user","content":"more"}]}`, strings.Join(blocks, ","))
	if _, err := decodeReq([]byte(body)); err != nil {
		t.Errorf("the client's next request was rejected: %v\n%s", err, body)
	}
}

// TestServerStreamUnsignedReasoning: thinking this API made that carries
// neither a signature nor encrypted data writes no block in a stream, as it
// writes none in a whole reply; the text is not written either.
func TestServerStreamUnsignedReasoning(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "unsigned thought"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: "unsigned thought"})}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	wire, again := serverStream(t, events, EncodeOptions{})
	if got := wireEvents(t, wire); strings.Join(got, " ") != "message_start message_delta message_stop" {
		t.Errorf("unsigned reasoning wrote a block: %v\n%s", got, wire)
	}
	if parts := gather(t, again).Message.Parts; len(parts) != 0 {
		t.Errorf("the client saw unsigned reasoning: %+v", parts)
	}
	body, err := EncodeResponse(&fantasy.Response{
		Finish: fantasy.FinishStop,
		Info:   fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"},
		Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: "unsigned thought"})},
		}},
	}, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0}}` {
		t.Errorf("a whole reply wrote unsigned thinking: %s", body)
	}
}

// TestServerStreamSignedReasoningHeld: signed thinking this API made writes
// its held deltas as thinking_delta events, then the signature, then the
// block's stop: the order the client reads back as signed thinking.
func TestServerStreamSignedReasoningHeld(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "let me "},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "think"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: "let me think", Signature: []byte("sig")})}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	wire, again := serverStream(t, events, EncodeOptions{})
	if got := wireEvents(t, wire); strings.Join(got, " ") != "message_start content_block_start content_block_delta content_block_delta content_block_delta content_block_stop message_delta message_stop" {
		t.Errorf("events %v\n%s", got, wire)
	}
	for _, s := range []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"let me "}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"think"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
	} {
		if !bytes.Contains(wire, []byte(s)) {
			t.Errorf("stream lacks %s:\n%s", s, wire)
		}
	}
	if i, j := strings.Index(string(wire), `"thinking":"think"`), strings.Index(string(wire), `"signature":"sig"`); i < 0 || j < 0 || i > j {
		t.Errorf("the signature precedes the held thinking:\n%s", wire)
	}
	checkEvents(t, events, again, true)
}

// TestServerStreamReasoningProducerAtEnd: the producer and the signature or
// encrypted data are known only at a reasoning part's end. What the client
// converter keeps is written: this API's encrypted thinking as a
// redacted_thinking block (its text dropped); reasoning of another API,
// signed or encrypted, writes nothing.
func TestServerStreamReasoningProducerAtEnd(t *testing.T) {
	gemini := fantasy.ProducerOf("generatecontent", "gemini-x")
	openai := fantasy.ProducerOf("responses", "gpt-5")
	start := fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}}
	text := []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: "answer"},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "answer"}},
	}
	for name, end := range map[string]*fantasy.Reasoning{
		"gemini thought":        {Text: "gemini thinking", Signature: []byte("Z2Vt"), Producer: gemini},
		"openai encrypted item": {Text: "summary", Encrypted: []byte("b3BlbmFp"), Producer: openai},
	} {
		t.Run(name, func(t *testing.T) {
			events := []fantasy.Event{start,
				{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
				{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "thought"},
				{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: end}},
			}
			events = append(events, text...)
			events = append(events, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
			wire, again := serverStream(t, events, EncodeOptions{})
			if bytes.Contains(wire, []byte(`"thinking`)) || bytes.Contains(wire, []byte("redacted_thinking")) {
				t.Errorf("another API's reasoning reached the wire:\n%s", wire)
			}
			if parts := gather(t, again).Message.Parts; len(parts) != 1 || parts[0].Text != "answer" {
				t.Errorf("the client saw more than the text: %+v", parts)
			}
		})
	}
	// Encrypted thinking this API made goes whole, even when its text was
	// streamed first: the client converter sends the data alone.
	wire, again := serverStream(t, []fantasy.Event{
		start,
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "summary"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: "summary", Encrypted: []byte("ZW5j")})}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}, EncodeOptions{})
	if got := wireEvents(t, wire); strings.Join(got, " ") != "message_start content_block_start content_block_stop message_delta message_stop" {
		t.Errorf("events %v\n%s", got, wire)
	}
	if !bytes.Contains(wire, []byte(`"content_block":{"type":"redacted_thinking","data":"ZW5j"}`)) || bytes.Contains(wire, []byte("thinking_delta")) {
		t.Errorf("encrypted thinking was not written as redacted thinking alone:\n%s", wire)
	}
	if r := gather(t, again).Message.Parts[0].Reasoning; r == nil || string(r.Encrypted) != "ZW5j" || r.Text != "" {
		t.Errorf("the client read %+v, want the encrypted data alone", r)
	}
}

// TestServerStreamPingWhileReasoningHeld: a keepalive that arrives while a
// reasoning part is held is written when the part's block opens, right
// after its content_block_start, as a ping held for any other part is.
func TestServerStreamPingWhileReasoningHeld(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "x"},
		{Kind: fantasy.EventKeepalive},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: "x", Signature: []byte("sig")})}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	wire, _ := serverStream(t, events, EncodeOptions{})
	if got := wireEvents(t, wire); strings.Join(got, " ") != "message_start content_block_start ping content_block_delta content_block_delta content_block_stop message_delta message_stop" {
		t.Errorf("events %v\n%s", got, wire)
	}
}

// TestServerStreamPingHeldByDroppedReasoning: when the held reasoning part
// writes no block, a ping that arrived meanwhile stays held for the next
// block, which opens with the ping right after its content_block_start.
func TestServerStreamPingHeldByDroppedReasoning(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "x"},
		{Kind: fantasy.EventKeepalive},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: "x"})}}, // unsigned: no block
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: "answer"},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "answer"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	wire, _ := serverStream(t, events, EncodeOptions{})
	if got := wireEvents(t, wire); strings.Join(got, " ") != "message_start content_block_start ping content_block_delta content_block_stop message_delta message_stop" {
		t.Errorf("events %v\n%s", got, wire)
	}
}
