package messages

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/transport"
)

// serverClient answers every request with body, as an event stream or as
// one JSON reply.
func serverClient(body []byte, streamed bool) *Client {
	return &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: funcRT(func(r *http.Request) (*http.Response, error) {
		ctype := "application/json"
		if streamed {
			ctype = "text/event-stream"
		}
		h := http.Header{"Content-Type": {ctype}}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}}}
}

// gather folds events into the response they describe.
// serverEvents is body as the v2 client reports it, for a request of model.
func serverEvents(t *testing.T, body []byte, streamed bool, model string) []fantasy.Event {
	t.Helper()
	var out []fantasy.Event
	for ev, err := range serverClient(body, streamed).Stream(t.Context(), &fantasy.Request{Model: model}) {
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

// checkEvents fails unless want and got are the same stream: the same event
// kinds and indexes, and the same collected response. strict also requires
// the same deltas event by event, which holds when want came from a client
// but not when a part's end carries what its deltas did not.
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
		if a.Kind != b.Kind || a.Text != b.Text || a.Cache != b.Cache && (a.Cache == nil || b.Cache == nil || *a.Cache != *b.Cache) {
			t.Errorf("part %d: got %v %q, want %v %q", i, b.Kind, b.Text, a.Kind, a.Text)
		}
		if (a.Reasoning == nil) != (b.Reasoning == nil) {
			t.Fatalf("part %d: reasoning got %+v, want %+v", i, b.Reasoning, a.Reasoning)
		}
		if a.Reasoning != nil && (a.Reasoning.Text != b.Reasoning.Text || !bytes.Equal(a.Reasoning.Signature, b.Reasoning.Signature) || !bytes.Equal(a.Reasoning.Encrypted, b.Reasoning.Encrypted)) {
			t.Errorf("part %d reasoning: got %+v, want %+v", i, b.Reasoning, a.Reasoning)
		}
		if (a.ToolCall == nil) != (b.ToolCall == nil) {
			t.Fatalf("part %d: tool call got %+v, want %+v", i, b.ToolCall, a.ToolCall)
		}
		if a.ToolCall != nil && (a.ToolCall.ID != b.ToolCall.ID || a.ToolCall.Name != b.ToolCall.Name || a.ToolCall.Invalid != b.ToolCall.Invalid || !sameJSON(a.ToolCall.Input, b.ToolCall.Input)) {
			t.Errorf("part %d tool call: got %+v, want %+v", i, b.ToolCall, a.ToolCall)
		}
		if (a.Provider == nil) != (b.Provider == nil) || a.Provider != nil && (a.Provider.Type != b.Provider.Type || !sameJSON(a.Provider.Data, b.Provider.Data)) {
			t.Errorf("part %d provider: got %+v, want %+v", i, b.Provider, a.Provider)
		}
		if len(a.Annotations) != len(b.Annotations) {
			t.Errorf("part %d annotations: got %d, want %d", i, len(b.Annotations), len(a.Annotations))
		}
	}
	// Deltas and keepalives do not survive collection: compare them in order.
	// kinds lists each event as index:kind; without its second result, the
	// steps without deltas, by kind only, since a part that writes no block
	// moves the indexes after it.
	kinds := func(evs []fantasy.Event) (all, noDeltas []string) {
		for _, ev := range evs {
			step := fmt.Sprintf("%d:%d", ev.Index, ev.Kind)
			all = append(all, step)
			switch ev.Kind {
			case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
			default:
				noDeltas = append(noDeltas, fmt.Sprint(ev.Kind))
			}
		}
		return all, noDeltas
	}
	kind := func(evs []fantasy.Event) []string {
		var out []string
		for _, ev := range evs {
			switch ev.Kind {
			case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
				out = append(out, fmt.Sprintf("%d:%d", ev.Index, ev.Kind))
			case fantasy.EventUsage, fantasy.EventStart, fantasy.EventPartStart, fantasy.EventPartEnd, fantasy.EventKeepalive, fantasy.EventFinish:
				out = append(out, fmt.Sprintf("%d:%d", ev.Index, ev.Kind))
			}
		}
		return out
	}
	if !strict {
		_, a := kinds(want)
		_, b := kinds(got)
		if strings.Join(a, " ") != strings.Join(b, " ") {
			t.Errorf("event sequence differs\ngot  %s\nwant %s", strings.Join(b, " "), strings.Join(a, " "))
		}
		return
	}
	if a, b := kind(want), kind(got); strings.Join(a, " ") != strings.Join(b, " ") {
		t.Errorf("event sequence differs\ngot  %s\nwant %s", strings.Join(b, " "), strings.Join(a, " "))
	}
	for i := range min(len(want), len(got)) {
		a, b := want[i], got[i]
		if (a.Kind == fantasy.EventTextDelta || a.Kind == fantasy.EventReasoningDelta || a.Kind == fantasy.EventToolInputDelta) && a.Delta != b.Delta {
			t.Errorf("delta %d differs: got %q, want %q", i, b.Delta, a.Delta)
		}
	}
}

// sameJSON compares two raw JSON values by meaning.
func sameJSON(a, b jsontext.Value) bool {
	return len(cassette.BodyDiff(a, b)) == 0
}

func TestEncodeResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []fantasy.Event
		want   string // facts about the wire body
		absent string
	}{
		{"text", []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"}},
			{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 12, CacheReadTokens: 4}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventTextDelta, Index: 0, Delta: "Hel"},
			{Kind: fantasy.EventTextDelta, Index: 0, Delta: "lo"},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "Hello"}},
			{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{OutputTokens: 3}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}, `"stop_reason":"end_turn"`, ""},
		{"thinking, redacted thinking and a tool call", []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_2", Model: "claude-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{})}},
			{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "let me think"},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Text: "let me think", Signature: []byte("c2ln")})}},
			{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{})}},
			{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: thinkingOf(fantasy.Reasoning{Encrypted: []byte("ZW5j")})}},
			{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_1", Name: "get_weather"}}},
			{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"city":`},
			{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `"Paris"}`},
			{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_1", Name: "get_weather", Input: jsontext.Value(`{"city":"Paris"}`)}}},
			{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{OutputTokens: 9}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
		}, `"stop_reason":"tool_use"`, ""},
		{"server tool block", []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_3", Model: "claude-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: fantasy.ProducerOf(API, "claude-x"), Type: "server_tool_use"}}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: fantasy.ProducerOf(API, "claude-x"), Type: "server_tool_use", Data: jsontext.Value(`{"type":"server_tool_use","id":"toolu_9","name":"web_search","input":{"query":"x"}}`)}}},
			{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventTextDelta, Index: 1, Delta: "done"},
			{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "done"}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}, `"type":"server_tool_use"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := gather(t, tc.events)
			body, err := EncodeResponse(resp, EncodeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(body, []byte(tc.want)) || tc.absent != "" && bytes.Contains(body, []byte(tc.absent)) {
				t.Fatalf("body lacks %q (or has %q): %s", tc.want, tc.absent, body)
			}
			if !bytes.Contains(body, []byte(`"type":"message"`)) || !bytes.Contains(body, []byte(`"role":"assistant"`)) {
				t.Fatalf("not a message: %s", body)
			}
			checkEvents(t, tc.events, serverEvents(t, body, false, "claude-x"), false)
		})
	}
	// A cut tool call stops the reply on max_tokens and comes back
	// Invalid; a whole reply cannot carry its partial arguments.
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_4", Model: "claude-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_t", Name: "save"}}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "toolu_t", Name: "save", Input: jsontext.Value(`"{"text":"a`), Invalid: true}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	body, err := EncodeResponse(gather(t, events), EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"stop_reason":"max_tokens"`)) || !bytes.Contains(body, []byte(`"id":"msg_4"`)) {
		t.Fatalf("cut call not reported: %s", body)
	}
	got := gather(t, serverEvents(t, body, false, "claude-x"))
	call := got.Message.ToolCalls()[0]
	if got.Finish != fantasy.FinishLength || !call.Invalid || call.ID != "toolu_t" || call.Name != "save" {
		t.Fatalf("cut call did not survive: %+v", got)
	}
	// The two kinds the client tells apart by message round-trip.
	for kind, typ := range map[fantasy.ErrorKind]string{fantasy.ErrContextOverflow: "invalid_request_error", fantasy.ErrReasoningRejected: "invalid_request_error"} {
		d, _ := serverError(&fantasy.Error{Kind: kind})
		if got := errorKind(fantasy.KindOf(nil), typ, d.Message); got != kind {
			t.Errorf("client reads a %v error with the default message as %v", kind, got)
		}
	}
	if _, err := EncodeResponse(nil, EncodeOptions{}); err == nil {
		t.Fatal("nil response encoded")
	}
}

func TestEncodeResponseUsage(t *testing.T) {
	resp := &fantasy.Response{
		Finish: fantasy.FinishStop,
		Usage:  fantasy.Usage{InputTokens: 100, CacheReadTokens: 60, CacheWriteTokens: 20, OutputTokens: 7},
		Info:   fantasy.ResponseInfo{ID: "msg_u", Model: "claude-x"},
	}
	body, err := EncodeResponse(resp, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"input_tokens":20`, `"cache_creation_input_tokens":20`, `"cache_read_input_tokens":60`, `"output_tokens":7`} {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("usage lacks %s: %s", want, body)
		}
	}
	// The client folds the cache counters back into InputTokens.
	if got := gather(t, serverEvents(t, body, false, "claude-x")).Usage; got != resp.Usage {
		t.Errorf("usage: got %+v, want %+v", got, resp.Usage)
	}
	// A generated id is message-shaped.
	body, _ = EncodeResponse(&fantasy.Response{Finish: fantasy.FinishStop}, EncodeOptions{})
	if !bytes.Contains(body, []byte(`"id":"msg_`)) {
		t.Errorf("no message id: %s", body)
	}
}

func TestEncodeErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		kind   fantasy.ErrorKind
		status int
		typ    string
		msg    string // the message the wire carries; "" keeps the provider's
	}{
		{fantasy.ErrUnknown, 500, "api_error", "upstream request failed"},
		{fantasy.ErrAuth, 401, "authentication_error", "authentication error"},
		{fantasy.ErrRateLimit, 429, "rate_limit_error", "rate limit error"},
		{fantasy.ErrQuota, 400, "billing_error", "billing error"},
		{fantasy.ErrOverloaded, 529, "overloaded_error", "overloaded error"},
		{fantasy.ErrTransient, 500, "api_error", "upstream request failed"},
		{fantasy.ErrContextOverflow, 400, "invalid_request_error", ""},
		{fantasy.ErrInvalidRequest, 400, "invalid_request_error", ""},
		{fantasy.ErrNotFound, 404, "not_found_error", "not found error"},
		{fantasy.ErrContentFilter, 400, "invalid_request_error", ""},
		{fantasy.ErrReasoningRejected, 400, "invalid_request_error", ""},
		// 499 is not documented; the timeout's type is the closest the client
		// classifies (as transient) where a type of its own reads as unknown.
		{fantasy.ErrCanceled, 499, "timeout_error", "request canceled"},
	} {
		t.Run(tc.kind.String(), func(t *testing.T) {
			err := fmt.Errorf("gateway: %w", &fantasy.Error{Kind: tc.kind, Message: "bad \"thing\"", Param: "model", RequestID: "req_1"})
			status, _, body := EncodeError(err)
			if status != tc.status {
				t.Fatalf("EncodeError = status %d", status)
			}
			want := tc.msg
			if want == "" {
				want = `bad "thing"`
			}
			wire := parseError(body)
			if wire.Type != "error" || wire.Error.Message != want || wire.Error.Type != tc.typ || wire.RequestID != "req_1" {
				t.Fatalf("body %s parsed as %+v", body, wire)
			}
		})
	}
}

func TestEncodeErrorDefaultsAndRedaction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		typ    string
		msg    string
	}{
		{"context overflow", &fantasy.Error{Kind: fantasy.ErrContextOverflow}, 400, "invalid_request_error", "prompt is too long"},
		{"reasoning rejected", &fantasy.Error{Kind: fantasy.ErrReasoningRejected}, 400, "invalid_request_error", "thinking signature"},
		{"invalid request", &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Param: "max_tokens"}, 400, "invalid_request_error", "invalid request"},
		{"overloaded", &fantasy.Error{Kind: fantasy.ErrOverloaded}, 529, "overloaded_error", "overloaded error"},
		{"auth secret", &fantasy.Error{Kind: fantasy.ErrAuth, Message: "secret AKIAIOSFODNN7EXAMPLE"}, 401, "authentication_error", "authentication error"},
		{"quota secret", &fantasy.Error{Kind: fantasy.ErrQuota, Message: "secret org-123"}, 400, "billing_error", "billing error"},
		{"transient secret", &fantasy.Error{Kind: fantasy.ErrTransient, Message: "<html>secret proxy</html>"}, 500, "api_error", "upstream request failed"},
		{"unknown secret", &fantasy.Error{Kind: fantasy.ErrUnknown, Message: "arn:aws:secret"}, 500, "api_error", "upstream request failed"},
		{"plain", errors.New("dial tcp 10.1.2.3:443: connection refused"), 500, "api_error", "upstream request failed"},
		{"credentials in a cause", &fantasy.Error{Kind: fantasy.ErrTransient, Cause: errors.New("Post https://user:secret@example.test/v1: timeout")}, 500, "api_error", "upstream request failed"},
		{"deadline", context.DeadlineExceeded, 408, "timeout_error", "upstream request timed out"},
		{"wrapped deadline", fmt.Errorf("read: %w", context.DeadlineExceeded), 408, "timeout_error", "upstream request timed out"},
		{"canceled", context.Canceled, 499, "timeout_error", "request canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := EncodeError(tc.err)
			if status != tc.status {
				t.Fatalf("EncodeError = status %d", status)
			}
			wire := parseError(body)
			if wire.Error.Type != tc.typ || !strings.Contains(wire.Error.Message, tc.msg) {
				t.Fatalf("body %s parsed as %+v, want %s containing %q", body, wire, tc.typ, tc.msg)
			}
			if strings.Contains(string(body), "secret") || strings.Contains(string(body), "10.1.2.3") {
				t.Fatalf("internal error text reached the client: %s", body)
			}
		})
	}
	status, _, body := EncodeError(nil)
	if status != 500 || !bytes.Contains(body, []byte(`"type":"error"`)) {
		t.Fatalf("nil: status %d, body %s", status, body)
	}
}

// TestEncodeErrorUpstreamStatus: the upstream status tells apart failures
// the kind folds, and the client classifies each body it reads back.
func TestEncodeErrorUpstreamStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		typ    string
		msg    string
		kind   fantasy.ErrorKind
	}{
		{"forbidden", &fantasy.Error{Kind: fantasy.ErrAuth, Status: 403, Message: "nope"}, 403, "permission_error", "permission error", fantasy.ErrAuth},
		{"body too large", &fantasy.Error{Kind: fantasy.ErrContextOverflow, Status: 413}, 413, "request_too_large", "request is too large", fantasy.ErrContextOverflow},
		{"prompt too long", &fantasy.Error{Kind: fantasy.ErrContextOverflow, Status: 400}, 400, "invalid_request_error", "prompt is too long", fantasy.ErrContextOverflow},
		{"canceled", fmt.Errorf("ctx: %w", context.Canceled), 499, "timeout_error", "request canceled", fantasy.ErrTransient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := EncodeError(tc.err)
			if status != tc.status {
				t.Fatalf("EncodeError = status %d", status)
			}
			// What the client makes of the same body, whole and in a stream.
			body = bytes.Replace(body, []byte(`"type":"error"`), []byte(`"type":"error","request_id":"req_9"`), 1)
			wire := parseError(body)
			if wire.Error.Type != tc.typ || wire.Error.Message != tc.msg {
				t.Fatalf("body %s parsed as %+v, want %s %q", body, wire, tc.typ, tc.msg)
			}
			// In a stream an error event has no status: the type alone.
			if got := errorKind(fantasy.ErrUnknown, wire.Error.Type, wire.Error.Message); got != tc.kind {
				t.Errorf("client reads the type back as %v, want %v", got, tc.kind)
			}
			if got := statusError(&transport.StatusError{Status: status, Body: body}); got.Kind != tc.kind || got.Message != tc.msg || got.RequestID != "req_9" {
				t.Errorf("client reads the %d reply back as %+v, want %v", status, got, tc.kind)
			}
		})
	}
}

// TestEncodeResponseSkipsParts: a part with no Messages block writes none,
// as the stream encoder does. The rules are the client converter's: a
// reasoning or provider part is written only when this API made it,
// thinking needs a signature, redacted thinking goes alone, and a provider
// block is a JSON object. Nothing here may reach the wire as a block
// without a type; every body parses back with the client.
func TestEncodeResponseSkipsParts(t *testing.T) {
	ours := fantasy.ProducerOf(API, "claude-x")
	gemini := fantasy.ProducerOf("generatecontent", "gemini-x")
	openai := fantasy.ProducerOf("responses", "gpt-5")
	sig := []byte("c2ln")
	for _, tc := range []struct {
		name  string
		parts []fantasy.Part
	}{
		{"nil reasoning", []fantasy.Part{{Kind: fantasy.PartReasoning}}},
		{"nil tool call", []fantasy.Part{{Kind: fantasy.PartToolCall}}},
		{"provider without data", []fantasy.Part{{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: ours, Type: "future_block"}}}},
		{"provider with a null", []fantasy.Part{{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: ours, Type: "future_block", Data: jsontext.Value(`null`)}}}},
		{"provider with an array", []fantasy.Part{{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: ours, Type: "future_block", Data: jsontext.Value(`[]`)}}}},
		{"provider with a string", []fantasy.Part{{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: ours, Type: "future_block", Data: jsontext.Value(`"x"`)}}}},
		{"another API's provider block", []fantasy.Part{{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: gemini, Type: "gemini_grounding", Data: jsontext.Value(`{"type":"gemini_grounding","x":1}`)}}}},
		{"producerless provider block", []fantasy.Part{{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Type: "web_search_tool_result", Data: jsontext.Value(`{"type":"web_search_tool_result","content":[]}`)}}}},
		{"gemini reasoning", []fantasy.Part{{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: gemini, Text: "thought", Signature: []byte("Z2Vt")}}}},
		{"openai encrypted reasoning", []fantasy.Part{{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: openai, Encrypted: []byte("enc")}}}},
		{"producerless reasoning", []fantasy.Part{{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "thought", Signature: sig}}}},
		{"unsigned thinking", []fantasy.Part{{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: ours, Text: "thought"}}}},
		{"empty text", []fantasy.Part{{Kind: fantasy.PartText}}},
		{"file", []fantasy.Part{{Kind: fantasy.PartFile, File: &fantasy.File{MediaType: "image/png", Data: []byte("x")}}}},
		{"tool result", []fantasy.Part{{Kind: fantasy.PartToolResult, ToolResult: &fantasy.ToolResult{CallID: "c", Parts: []fantasy.Part{fantasy.TextPart("r")}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := EncodeResponse(&fantasy.Response{
				Finish:  fantasy.FinishStop,
				Info:    fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"},
				Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: tc.parts},
			}, EncodeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0}}` {
				t.Fatalf("a part without a block reached the wire: %s", body)
			}
			if len(gather(t, serverEvents(t, body, false, "claude-x")).Message.Parts) != 0 {
				t.Fatalf("the client saw a part in %s", body)
			}
		})
	}
	// What this API made is written, each as the client sends it back.
	for _, tc := range []struct {
		name string
		part fantasy.Part
		want string
	}{
		{"signed thinking", fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: ours, Text: "t", Signature: sig}},
			`{"type":"thinking","thinking":"t","signature":"c2ln"}`},
		{"signed thinking, no text", fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: ours, Signature: sig}},
			`{"type":"thinking","thinking":"","signature":"c2ln"}`},
		// Redacted thinking that also carries text is the data alone.
		{"redacted thinking with text", fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: ours, Text: "summary", Encrypted: []byte("ZW5j")}},
			`{"type":"redacted_thinking","data":"ZW5j"}`},
		{"provider block", fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: ours, Type: "future_block", Data: jsontext.Value(`{"type":"future_block","x":1}`)}},
			`{"type":"future_block","x":1}`},
		{"text", fantasy.Part{Kind: fantasy.PartText, Text: "hi"}, `{"type":"text","text":"hi"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := EncodeResponse(&fantasy.Response{
				Finish:  fantasy.FinishStop,
				Info:    fantasy.ResponseInfo{ID: "msg_1", Model: "claude-x"},
				Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{tc.part}},
			}, EncodeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if want := `"content":[` + tc.want + `]`; !bytes.Contains(body, []byte(want)) {
				t.Fatalf("body lacks %s: %s", want, body)
			}
			if parts := gather(t, serverEvents(t, body, false, "claude-x")).Message.Parts; len(parts) != 1 || parts[0].Kind != tc.part.Kind {
				t.Fatalf("the client read %d parts from %s", len(parts), body)
			}
		})
	}
}
