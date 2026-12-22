package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"testing"

	"charm.land/fantasy/v2"
)

// encodeReply gathers events into a response, encodes it as one Response
// object, and reads it back with the v2 client.
func encodeReply(t *testing.T, events []fantasy.Event) (body []byte, again []fantasy.Event) {
	t.Helper()
	resp := gather(t, events)
	body, err := EncodeResponse(resp, EncodeOptions{})
	if err != nil {
		t.Fatalf("EncodeResponse: %v", err)
	}
	model := resp.Info.Model
	return body, serverEvents(t, body, false, model)
}

func TestEncodeResponse(t *testing.T) {
	producer := fantasy.ProducerOf(API, "gpt-x")
	for _, tc := range []struct {
		name   string
		events []fantasy.Event
		want   string
		absent string
	}{
		{"text and usage", []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_a", Model: "gpt-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "Hello"}},
			{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 12, CacheReadTokens: 4, OutputTokens: 3, ReasoningTokens: 1}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}, `"status":"completed"`, `"reasoning"`},
		{"reasoning, encrypted reasoning and a tool call", []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_b", Model: "gpt-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer}}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer, ID: "rs_1", Text: "think", Encrypted: []byte("ZW5j")}}},
			{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_1", ItemID: "fc_1", Name: "f"}}},
			{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_1", ItemID: "fc_1", Name: "f", Input: jsontext.Value(`{"x":1}`)}}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
		}, `"encrypted_content":"ZW5j"`, ""},
		{"annotations", []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_c", Model: "gpt-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "cited", Annotations: []fantasy.Annotation{
				{Producer: producer, Type: "url_citation", URL: "https://x.test", Title: "t", Start: 0, End: 5, Raw: jsontext.Value(`{"type":"url_citation","url":"https://x.test","title":"t","start_index":0,"end_index":5}`)},
			}}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}, `"type":"url_citation"`, ""},
		{"provider item from this API", []fantasy.Event{
			{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_d", Model: "gpt-x"}},
			{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: "web_search_call"}}},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: "web_search_call", Data: jsontext.Value(`{"type":"web_search_call","id":"ws_1","status":"completed"}`)}}},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}, `"type":"web_search_call"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, again := encodeReply(t, tc.events)
			if !bytes.Contains(body, []byte(tc.want)) || tc.absent != "" && bytes.Contains(body, []byte(tc.absent)) {
				t.Fatalf("body lacks %q (or has %q): %s", tc.want, tc.absent, body)
			}
			if !bytes.Contains(body, []byte(`"object":"response"`)) {
				t.Fatalf("not a response object: %s", body)
			}
			checkEvents(t, tc.events, again, false)
		})
	}
}

func TestEncodeResponseNil(t *testing.T) {
	if _, err := EncodeResponse(nil, EncodeOptions{}); err == nil || fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Fatalf("EncodeResponse(nil, EncodeOptions{}) = %v, want invalid request", err)
	}
}

func TestEncodeResponseInvalidCall(t *testing.T) {
	partial := `{"x":`
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_e", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_cut", Name: "f"}}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_cut", Name: "f", Input: jsontext.Value(fmt.Sprintf("%q", partial)), Invalid: true}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}, // a cut call forces length
	}
	body, again := encodeReply(t, events)
	if !bytes.Contains(body, []byte(`"status":"incomplete"`)) || !bytes.Contains(body, []byte(`"reason":"max_output_tokens"`)) {
		t.Fatalf("cut call not incomplete: %s", body)
	}
	got := gather(t, again)
	if got.Finish != fantasy.FinishLength {
		t.Errorf("finish %v, want length", got.Finish)
	}
	calls := got.Message.ToolCalls()
	if len(calls) != 1 || !calls[0].Invalid {
		t.Fatalf("cut call lost: %+v", calls)
	}
}

func TestEncodeResponseContentFilter(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_f", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "no"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishContentFilter},
	}
	body, again := encodeReply(t, events)
	if !bytes.Contains(body, []byte(`"reason":"content_filter"`)) {
		t.Fatalf("content filter not reported: %s", body)
	}
	if got := gather(t, again); got.Finish != fantasy.FinishContentFilter {
		t.Errorf("finish %v, want content filter", got.Finish)
	}
}

func TestEncodeResponseEmptyOutput(t *testing.T) {
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_g", Model: "gpt-x"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	body, again := encodeReply(t, events)
	if !bytes.Contains(body, []byte(`"output":[]`)) {
		t.Fatalf("empty output not []: %s", body)
	}
	checkEvents(t, events, again, false)
}

func TestEncodeResponseParallelCallsAndForeignProvider(t *testing.T) {
	foreign := fantasy.ProducerOf("messages", "claude-x")
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_h", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c1", Name: "f"}}},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c1", Name: "f", Input: jsontext.Value(`{"a":1}`)}}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c2", Name: "g"}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c2", Name: "g", Input: jsontext.Value(`{"b":2}`)}}},
		// A provider part from another API has no Responses shape: left out.
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: foreign, Type: "server_tool_use"}}},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: foreign, Type: "server_tool_use", Data: jsontext.Value(`{"type":"server_tool_use","id":"x"}`)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	body, again := encodeReply(t, events)
	if bytes.Contains(body, []byte("server_tool_use")) {
		t.Errorf("foreign provider part leaked: %s", body)
	}
	got := gather(t, again)
	calls := got.Message.ToolCalls()
	if len(calls) != 2 || calls[0].ID != "c1" || calls[1].ID != "c2" {
		t.Fatalf("parallel calls lost: %+v", calls)
	}
	// The foreign part is dropped, so the gathered want drops it too.
	checkEvents(t, append(events[:5], events[7:]...), again, false)
}
