package google

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

// rawSignature is not valid UTF-8, like most signatures Gemini returns.
var rawSignature = []byte{0x12, 0xff, 0x00, 0xc3, 0x28, 0xa0, 0xfe, 0x80}

// signatureServer answers every request with one candidate holding parts, as
// SSE for streaming calls and plain JSON otherwise, and records the last
// request body.
func signatureServer(t *testing.T, parts []map[string]any) (url string, lastBody func() []byte) {
	t.Helper()

	encoded, err := json.Marshal(map[string]any{
		"candidates": []map[string]any{{
			"content":      map[string]any{"role": "model", "parts": parts},
			"finishReason": "STOP",
		}},
		"usageMetadata": map[string]any{"totalTokenCount": 1},
	})
	require.NoError(t, err)

	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		if strings.Contains(r.URL.Path, "streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + string(encoded) + "\r\n\r\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encoded)
	}))
	t.Cleanup(server.Close)
	return server.URL, func() []byte { return body }
}

// replayedParts sends an assistant message holding a reasoning part with
// metadata followed by next, and returns the model parts of the request.
func replayedParts(t *testing.T, metadata *ReasoningMetadata, next fantasy.MessagePart) []map[string]any {
	t.Helper()

	url, lastBody := signatureServer(t, []map[string]any{{"text": "ok"}})
	_, err := objectStreamModel(t, url).Generate(t.Context(), fantasy.Call{
		Prompt: fantasy.Prompt{
			fantasy.NewUserMessage("Hi"),
			{
				Role: fantasy.MessageRoleAssistant,
				Content: []fantasy.MessagePart{
					fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{Name: metadata}},
					next,
				},
			},
			fantasy.NewUserMessage("Go on"),
		},
	})
	require.NoError(t, err)

	var request struct {
		Contents []struct {
			Role  string           `json:"role"`
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	require.NoError(t, json.Unmarshal(lastBody(), &request))
	require.Len(t, request.Contents, 3)
	require.Equal(t, "model", request.Contents[1].Role)
	return request.Contents[1].Parts
}

// wireSignature is how the API expects rawSignature in a JSON request.
func wireSignature(t *testing.T) string {
	t.Helper()
	encoded, err := json.Marshal(rawSignature)
	require.NoError(t, err)
	var s string
	require.NoError(t, json.Unmarshal(encoded, &s))
	return s
}

func TestThoughtSignatureSurvivesJSONRoundTrip(t *testing.T) {
	t.Parallel()

	thought := map[string]any{"text": "thinking", "thought": true}
	text := map[string]any{"text": "answer", "thoughtSignature": rawSignature}
	call := map[string]any{
		"functionCall":     map[string]any{"name": "view", "args": map[string]any{"path": "a.txt"}},
		"thoughtSignature": rawSignature,
	}
	thoughtSigned := map[string]any{"text": "thinking", "thought": true, "thoughtSignature": rawSignature}
	textPart := fantasy.TextPart{Text: "answer"}
	callPart := fantasy.ToolCallPart{ToolCallID: "call_1", ToolName: "view", Input: `{"path":"a.txt"}`}

	tests := []struct {
		name         string
		parts        []map[string]any
		next         fantasy.MessagePart
		generateOnly bool
	}{
		{name: "text after thought", parts: []map[string]any{thought, text}, next: textPart},
		{name: "text without thought", parts: []map[string]any{text}, next: textPart},
		{name: "tool call after thought", parts: []map[string]any{thought, call}, next: callPart},
		{name: "tool call without thought", parts: []map[string]any{call}, next: callPart},
		// Streaming ignores a signature on the thought part itself.
		{name: "signed thought", parts: []map[string]any{thoughtSigned}, next: textPart, generateOnly: true},
	}

	check := func(t *testing.T, metadata *ReasoningMetadata, next fantasy.MessagePart) {
		t.Helper()
		require.NotNil(t, metadata)

		stored, err := json.Marshal(fantasy.ProviderOptions{Name: metadata})
		require.NoError(t, err)
		var raw map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(stored, &raw))
		loaded, err := fantasy.UnmarshalProviderOptions(raw)
		require.NoError(t, err)

		parts := replayedParts(t, GetReasoningMetadata(loaded), next)
		require.Len(t, parts, 1)
		require.Equal(t, wireSignature(t), parts[0]["thoughtSignature"])
	}

	for _, tt := range tests {
		t.Run("generate/"+tt.name, func(t *testing.T) {
			t.Parallel()
			url, _ := signatureServer(t, tt.parts)
			resp, err := objectStreamModel(t, url).Generate(t.Context(), fantasy.Call{
				Prompt: fantasy.Prompt{fantasy.NewUserMessage("Hi")},
			})
			require.NoError(t, err)

			var metadata *ReasoningMetadata
			for _, content := range resp.Content {
				if reasoning, ok := fantasy.AsContentType[fantasy.ReasoningContent](content); ok {
					metadata = GetReasoningMetadata(fantasy.ProviderOptions(reasoning.ProviderMetadata))
				}
			}
			check(t, metadata, tt.next)
		})

		if tt.generateOnly {
			continue
		}
		t.Run("stream/"+tt.name, func(t *testing.T) {
			t.Parallel()
			url, _ := signatureServer(t, tt.parts)
			stream, err := objectStreamModel(t, url).Stream(t.Context(), fantasy.Call{
				Prompt: fantasy.Prompt{fantasy.NewUserMessage("Hi")},
			})
			require.NoError(t, err)

			var metadata *ReasoningMetadata
			for part := range stream {
				require.NoError(t, part.Error)
				if part.Type == fantasy.StreamPartTypeReasoningEnd {
					metadata = GetReasoningMetadata(fantasy.ProviderOptions(part.ProviderMetadata))
				}
			}
			check(t, metadata, tt.next)
		})
	}
}

func TestUnusableThoughtSignatureIsOmitted(t *testing.T) {
	t.Parallel()

	// encoding/json replaces invalid UTF-8 with U+FFFD, which is how sessions
	// stored before signatures were base64-encoded lost them.
	damaged := strings.ToValidUTF8(string(rawSignature), "�")

	for name, signature := range map[string]string{"damaged": damaged, "empty": ""} {
		for kind, next := range map[string]fantasy.MessagePart{
			"text":      fantasy.TextPart{Text: "answer"},
			"tool call": fantasy.ToolCallPart{ToolCallID: "call_1", ToolName: "view", Input: `{}`},
		} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				parts := replayedParts(t, &ReasoningMetadata{Signature: signature}, next)
				require.Len(t, parts, 1)
				require.NotContains(t, parts[0], "thoughtSignature")
			})
		}
	}
}
