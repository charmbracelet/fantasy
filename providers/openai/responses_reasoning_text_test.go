package openai

import (
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

// mistralReasoningChunks is a trimmed Responses stream in the shape Mistral
// sends: the reasoning arrives as raw reasoning_text parts and events, not
// as the summary OpenAI sends.
var mistralReasoningChunks = []string{
	responsesSSEEvent("response.created", `{"type":"response.created","response":{"id":"resp_mistral","status":"in_progress","output":[]}}`),
	responsesSSEEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"content":[],"encrypted_content":null,"status":"in_progress"}}`),
	responsesSSEEvent("response.content_part.added", `{"type":"response.content_part.added","content_index":0,"item_id":"rs_1","output_index":0,"part":{"text":"","type":"reasoning_text"}}`),
	responsesSSEEvent("response.reasoning_text.delta", `{"type":"response.reasoning_text.delta","content_index":0,"item_id":"rs_1","output_index":0,"delta":"The user wants "}`),
	responsesSSEEvent("response.reasoning_text.delta", `{"type":"response.reasoning_text.delta","content_index":0,"item_id":"rs_1","output_index":0,"delta":"an answer."}`),
	responsesSSEEvent("response.reasoning_text.done", `{"type":"response.reasoning_text.done","content_index":0,"item_id":"rs_1","output_index":0,"text":"The user wants an answer."}`),
	responsesSSEEvent("response.content_part.done", `{"type":"response.content_part.done","content_index":0,"item_id":"rs_1","output_index":0,"part":{"text":"The user wants an answer.","type":"reasoning_text"}}`),
	responsesSSEEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","summary":[],"type":"reasoning","content":[{"text":"The user wants an answer.","type":"reasoning_text"}],"encrypted_content":null,"status":"completed"}}`),
	responsesSSEEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":1,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress","content":[]}}`),
	responsesSSEEvent("response.content_part.added", `{"type":"response.content_part.added","content_index":0,"item_id":"msg_1","output_index":1,"part":{"text":"","type":"output_text"}}`),
	responsesSSEEvent("response.output_text.delta", `{"type":"response.output_text.delta","content_index":0,"item_id":"msg_1","output_index":1,"delta":"42"}`),
	responsesSSEEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":1,"item":{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"text":"42","type":"output_text"}]}}`),
	responsesSSEEvent("response.completed", `{"type":"response.completed","response":{"id":"resp_mistral","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":7,"total_tokens":12}}}`),
}

func TestResponsesStream_ReasoningTextContent(t *testing.T) {
	t.Parallel()

	sms := newStreamingMockServer()
	defer sms.close()
	sms.chunks = mistralReasoningChunks

	model := newResponsesProvider(t, sms.server.URL)

	stream, err := model.Stream(t.Context(), fantasy.Call{Prompt: testPrompt})
	require.NoError(t, err)

	var parts []fantasy.StreamPart
	stream(func(part fantasy.StreamPart) bool {
		parts = append(parts, part)
		return true
	})

	var (
		reasoningText strings.Builder
		sawStart      bool
		sawEnd        bool
	)
	for _, part := range parts {
		switch part.Type {
		case fantasy.StreamPartTypeReasoningStart:
			sawStart = true
		case fantasy.StreamPartTypeReasoningDelta:
			reasoningText.WriteString(part.Delta)
		case fantasy.StreamPartTypeReasoningEnd:
			sawEnd = true
			metadata, ok := part.ProviderMetadata[Name].(*ResponsesReasoningMetadata)
			require.True(t, ok)
			require.Equal(t, []string{"The user wants an answer."}, metadata.Content)
		}
	}
	require.True(t, sawStart, "expected a reasoning start part")
	require.True(t, sawEnd, "expected a reasoning end part")
	require.Equal(t, "The user wants an answer.", reasoningText.String())
}

func TestResponsesGenerate_ReasoningTextContent(t *testing.T) {
	t.Parallel()

	server := newMockServer()
	defer server.close()
	server.response = map[string]any{
		"id":     "resp_mistral",
		"status": "completed",
		"output": []any{
			map[string]any{
				"id":                "rs_1",
				"type":              "reasoning",
				"summary":           []any{},
				"content":           []any{map[string]any{"text": "The user wants an answer.", "type": "reasoning_text"}},
				"encrypted_content": nil,
			},
			map[string]any{
				"id":      "msg_1",
				"type":    "message",
				"role":    "assistant",
				"status":  "completed",
				"content": []any{map[string]any{"text": "42", "type": "output_text"}},
			},
		},
		"usage": map[string]any{"input_tokens": 5, "output_tokens": 7, "total_tokens": 12},
	}

	model := newResponsesProvider(t, server.server.URL)

	resp, err := model.Generate(t.Context(), fantasy.Call{Prompt: testPrompt})
	require.NoError(t, err)
	require.Len(t, resp.Content, 2)

	reasoning, ok := resp.Content[0].(fantasy.ReasoningContent)
	require.True(t, ok)
	require.Equal(t, "The user wants an answer.", reasoning.Text)
	metadata, ok := reasoning.ProviderMetadata[Name].(*ResponsesReasoningMetadata)
	require.True(t, ok)
	require.Equal(t, []string{"The user wants an answer."}, metadata.Content)
}

func TestResponsesGenerate_ReasoningSummaryAndContent(t *testing.T) {
	t.Parallel()

	metadata := &ResponsesReasoningMetadata{
		Summary: []string{"summary"},
		Content: []string{"raw"},
	}
	require.Equal(t, "summary\nraw", metadata.Text())
}
