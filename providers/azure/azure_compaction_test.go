package azure

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"
	"github.com/stretchr/testify/require"
)

// Azure OpenAI runs the OpenAI provider's Responses model unchanged. So
// compaction goes through that model the same way. These tests check the
// two parts Azure changes, its own provider and its address. Its options
// keep the OpenAI provider's name.

const azureCompactionItem = `{"type":"compaction","id":"cmp_az","encrypted_content":"gAAAAB-azure-1"}`

func TestAzureResponses_Compaction(t *testing.T) {
	t.Parallel()

	var item map[string]any
	require.NoError(t, json.Unmarshal([]byte(azureCompactionItem), &item))
	reply := map[string]any{
		"id": "resp_az", "object": "response", "model": "gpt-5.3-codex", "status": "completed",
		"output": []any{item, map[string]any{
			"type": "message", "id": "msg_az", "role": "assistant", "status": "completed",
			"content": []any{map[string]any{"type": "output_text", "text": "Done.", "annotations": []any{}}},
		}},
		"usage": map[string]any{"input_tokens": 50, "output_tokens": 2, "total_tokens": 52},
	}
	type request struct {
		path string
		body map[string]any
	}
	requests := make(chan request, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		requests <- request{path: r.URL.Path, body: body}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	defer server.Close()
	await := func() request {
		t.Helper()
		select {
		case r := <-requests:
			return r
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for the request")
			return request{}
		}
	}

	provider, err := New(WithBaseURL(server.URL), WithAPIKey("test-api-key"), WithUseResponsesAPI())
	require.NoError(t, err)
	model, err := provider.LanguageModel(context.Background(), "gpt-5.3-codex")
	require.NoError(t, err)

	threshold := int64(200000)
	options := fantasy.ProviderOptions{openai.Name: &openai.ResponsesProviderOptions{
		ContextManagement: []openai.ResponsesContextManagement{{Type: openai.ResponsesContextManagementCompaction, CompactThreshold: &threshold}},
	}}
	response, err := model.Generate(context.Background(), fantasy.Call{
		Prompt:          fantasy.Prompt{fantasy.NewUserMessage("Hello")},
		ProviderOptions: options,
	})
	require.NoError(t, err)
	first := await()
	require.Equal(t, "/responses", first.path)
	require.Equal(t, []any{map[string]any{"type": "compaction", "compact_threshold": float64(200000)}}, first.body["context_management"])

	require.Len(t, response.Content, 2)
	reasoning, ok := fantasy.AsContentType[fantasy.ReasoningContent](response.Content[0])
	require.True(t, ok)
	compaction := openai.GetCompactionMetadata(fantasy.ProviderOptions(reasoning.ProviderMetadata))
	require.NotNil(t, compaction)
	require.JSONEq(t, azureCompactionItem, string(compaction.Item))

	_, err = model.Generate(context.Background(), fantasy.Call{
		Prompt: fantasy.Prompt{
			fantasy.NewUserMessage("Hello"),
			{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
				fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions(reasoning.ProviderMetadata)},
			}},
			fantasy.NewUserMessage("Again."),
		},
		ProviderOptions: options,
	})
	require.NoError(t, err)
	input, ok := await().body["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 3)
	sent, err := json.Marshal(input[1])
	require.NoError(t, err)
	require.JSONEq(t, azureCompactionItem, string(sent))
}
