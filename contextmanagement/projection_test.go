package contextmanagement

import (
	"encoding/json"
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openai"
	"github.com/stretchr/testify/require"
)

func TestProjectKeepsLatestProviderBoundaryAndTail(t *testing.T) {
	for name, options := range map[string]fantasy.ProviderOptions{
		"anthropic": {anthropic.Name: &anthropic.CompactionMetadata{Block: json.RawMessage(`{"type":"compaction","content":"summary"}`), Beta: "compact-2026-09-04"}},
		"openai":    {openai.Name: &openai.ResponsesCompactionMetadata{Item: json.RawMessage(`{"type":"compaction","encrypted_content":"opaque"}`)}},
	} {
		t.Run(name, func(t *testing.T) {
			item := fantasy.ReasoningPart{ProviderOptions: options}
			prompt := fantasy.Prompt{
				fantasy.NewUserMessage("old"),
				{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{item, fantasy.TextPart{Text: "old answer"}, item, fantasy.TextPart{Text: "new answer"}}},
				fantasy.NewUserMessage("continue"),
			}
			projected, found, err := Project(prompt)
			require.NoError(t, err)
			require.True(t, found)
			require.Len(t, projected, 2)
			require.Len(t, projected[0].Content, 2)
			require.Equal(t, "new answer", projected[0].Content[1].(fantasy.TextPart).Text)
			projected[0].Content[1] = fantasy.TextPart{Text: "changed"}
			require.Equal(t, "new answer", prompt[1].Content[3].(fantasy.TextPart).Text)
		})
	}
}

func TestProjectLeavesOrdinaryHistoryAloneAndRefusesBadBoundary(t *testing.T) {
	prompt := fantasy.Prompt{fantasy.NewUserMessage("keep me")}
	projected, found, err := Project(prompt)
	require.NoError(t, err)
	require.False(t, found)
	require.Equal(t, prompt, projected)
	prompt = append(prompt, fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
		fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{openai.Name: &openai.ResponsesCompactionMetadata{Item: json.RawMessage(`{`)}}},
	}})
	_, _, err = Project(prompt)
	require.Error(t, err)
}

func TestProjectRefusesInvalidMostRecentAnthropicBoundary(t *testing.T) {
	prompt := fantasy.Prompt{
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{openai.Name: &openai.ResponsesCompactionMetadata{Item: json.RawMessage(`{"type":"compaction"}`)}}},
			fantasy.TextPart{Text: "intervening answer"},
			fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{anthropic.Name: &anthropic.CompactionMetadata{Block: json.RawMessage(`{"type":"compaction"}`)}}},
		}},
	}
	view, found, err := Project(prompt)
	require.Error(t, err)
	require.False(t, found)
	require.Nil(t, view)
}
