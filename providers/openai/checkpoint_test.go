package openai

import (
	"context"
	"encoding/json"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestCheckpointPersistenceAndReplay(t *testing.T) {
	metadata := &ResponsesCompactionMetadata{Item: json.RawMessage(compactionItem)}
	checkpoint, ok := CheckpointFromReasoning(fantasy.ReasoningContent{
		ProviderMetadata: fantasy.ProviderMetadata{Name: metadata},
	})
	require.True(t, ok)
	metadata.Item[0] = 'x'
	data, err := json.Marshal(checkpoint)
	require.NoError(t, err)
	var restored CompactionCheckpoint
	require.NoError(t, json.Unmarshal(data, &restored))
	part, err := restored.ReasoningPart()
	require.NoError(t, err)
	require.Empty(t, part.Text)
	got := GetCompactionMetadata(part.Options())
	require.NotNil(t, got)
	require.JSONEq(t, compactionItem, string(got.Item))
	got.Item[0] = 'x'
	require.JSONEq(t, compactionItem, string(restored.Item))
}

func TestCheckpointRequestAfterStorage(t *testing.T) {
	checkpoint, ok := CheckpointFromReasoning(compactionContent(compactionItem))
	require.True(t, ok)
	data, err := json.Marshal(checkpoint)
	require.NoError(t, err)
	var restored CompactionCheckpoint
	require.NoError(t, json.Unmarshal(data, &restored))
	part, err := restored.ReasoningPart()
	require.NoError(t, err)
	server, bodies := newCapturingResponsesServer(compactionReply(compactionItem))
	defer server.Close()
	_, err = newResponsesProvider(t, server.URL).Generate(context.Background(), fantasy.Call{
		Prompt: fantasy.Prompt{
			{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{part}},
			fantasy.NewUserMessage("Continue"),
		},
	})
	require.NoError(t, err)
	body := awaitBody(t, bodies)
	items := body["input"].([]any)
	got, err := json.Marshal(items[0])
	require.NoError(t, err)
	require.JSONEq(t, compactionItem, string(got))
}

func TestCheckpointRejectsUnusableData(t *testing.T) {
	_, ok := CheckpointFromReasoning(fantasy.ReasoningContent{Text: "ordinary thinking"})
	require.False(t, ok)
	for _, item := range []string{"", "{", `{"type":"reasoning"}`} {
		_, err := (CompactionCheckpoint{Item: json.RawMessage(item)}).ReasoningPart()
		require.Error(t, err)
	}
}
