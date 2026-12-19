package anthropic

import (
	"context"
	"encoding/json"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestCheckpointPersistenceAndReplay(t *testing.T) {
	for _, beta := range []string{compactBeta, onDemandCompactBeta} {
		t.Run(beta, func(t *testing.T) {
			metadata := &CompactionMetadata{Block: json.RawMessage(onDemandBlock), Beta: beta}
			content := fantasy.ReasoningContent{Text: onDemandSummary, ProviderMetadata: fantasy.ProviderMetadata{Name: metadata}}
			checkpoint, ok := CheckpointFromReasoning(content)
			require.True(t, ok)
			metadata.Block[0] = 'x'
			data, err := json.Marshal(checkpoint)
			require.NoError(t, err)
			var restored CompactionCheckpoint
			require.NoError(t, json.Unmarshal(data, &restored))
			part, err := restored.ReasoningPart()
			require.NoError(t, err)
			require.Equal(t, onDemandSummary, part.Text)
			got := GetCompactionMetadata(part.Options())
			require.NotNil(t, got)
			require.JSONEq(t, onDemandBlock, string(got.Block))
			require.Equal(t, beta, got.Beta)
			got.Block[0] = 'x'
			require.JSONEq(t, onDemandBlock, string(restored.Block))
		})
	}
}

func TestCheckpointStreamStorageAndRequest(t *testing.T) {
	chunks := replyStream(messageDelta("compaction", nil), onDemandStart(),
		map[string]any{"type": "content_block_stop", "index": 0})
	server := newReplyServer(nil, chunks)
	defer server.Close()
	var checkpoint CompactionCheckpoint
	var found bool
	agent := fantasy.NewAgent(newTestModel(t, server.URL))
	_, err := agent.Stream(context.Background(), fantasy.AgentStreamCall{
		Prompt:          "Summarize this conversation",
		ProviderOptions: onDemandOptions(nil),
		OnReasoningEnd: func(_ string, content fantasy.ReasoningContent) error {
			checkpoint, found = CheckpointFromReasoning(content)
			return nil
		},
	})
	require.NoError(t, err)
	require.True(t, found)
	data, err := json.Marshal(checkpoint)
	require.NoError(t, err)
	var restored CompactionCheckpoint
	require.NoError(t, json.Unmarshal(data, &restored))
	part, err := restored.ReasoningPart()
	require.NoError(t, err)
	replay, calls := newCapturingServer(false)
	defer replay.Close()
	_, err = newTestModel(t, replay.URL).Generate(context.Background(), fantasy.Call{
		Prompt: fantasy.Prompt{
			{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{part}},
			fantasy.NewUserMessage("Continue"),
		},
	})
	require.NoError(t, err)
	call := awaitCaptured(t, calls)
	messages := call.body["messages"].([]any)
	first := messages[0].(map[string]any)
	block, err := json.Marshal(first["content"].([]any)[0])
	require.NoError(t, err)
	require.JSONEq(t, onDemandBlock, string(block))
	require.Contains(t, call.header.Values("Anthropic-Beta"), onDemandCompactBeta)
}

func TestCheckpointRejectsUnusableData(t *testing.T) {
	_, ok := CheckpointFromReasoning(fantasy.ReasoningContent{Text: "ordinary thinking"})
	require.False(t, ok)
	for _, checkpoint := range []CompactionCheckpoint{
		{},
		{Block: json.RawMessage(`{`), Beta: compactBeta},
		{Block: json.RawMessage(`{"type":"thinking","content":"x"}`), Beta: compactBeta},
		{Block: json.RawMessage(onDemandBlock)},
	} {
		_, err := checkpoint.ReasoningPart()
		require.Error(t, err)
	}
}

func TestResumeThresholdCompactionPreservesOptions(t *testing.T) {
	prompt := compactionPrompt(compactionBlockAsSent)
	part := prompt[1].Content[0].(fantasy.ReasoningPart)
	part.ProviderOptions[Name].(*CompactionMetadata).Beta = compactBeta
	keep := &ContextAmount{Type: ContextAmountThinkingTurns, Value: 2}
	original := &ProviderOptions{ContextManagement: &ContextManagement{Edits: []ContextEdit{{Type: ContextEditClearThinking, Keep: keep}}}}
	resumed, changed, err := ResumeThresholdCompaction(original, prompt)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, original.ContextManagement.Edits, 1)
	require.Len(t, resumed.ContextManagement.Edits, 2)
	require.Equal(t, ContextEditClearThinking, resumed.ContextManagement.Edits[0].Type)
	require.Equal(t, ContextEditCompact, resumed.ContextManagement.Edits[1].Type)
	again, changed, err := ResumeThresholdCompaction(resumed, prompt)
	require.NoError(t, err)
	require.False(t, changed)
	require.Same(t, resumed, again)
	_, _, err = ResumeThresholdCompaction(&ProviderOptions{Compaction: &Compaction{}}, prompt)
	require.Error(t, err)
	unchanged, changed, err := ResumeThresholdCompaction(nil, testPrompt())
	require.NoError(t, err)
	require.False(t, changed)
	require.Nil(t, unchanged)
}
