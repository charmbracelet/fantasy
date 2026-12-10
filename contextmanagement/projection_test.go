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
		anthropic.Name: {anthropic.Name: &anthropic.CompactionMetadata{Block: json.RawMessage(`{"type":"compaction","content":"summary"}`), Beta: "compact-2026-09-04"}},
		openai.Name:    {openai.Name: &openai.ResponsesCompactionMetadata{Item: json.RawMessage(`{"type":"compaction","encrypted_content":"opaque"}`)}},
	} {
		t.Run(name, func(t *testing.T) {
			item := fantasy.ReasoningPart{ProviderOptions: options}
			prompt := fantasy.Prompt{
				fantasy.NewUserMessage("old"),
				{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{item, fantasy.TextPart{Text: "old answer"}, item, fantasy.TextPart{Text: "new answer"}}},
				fantasy.NewUserMessage("continue"),
			}
			projected, found, err := Project(prompt, name)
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

func TestProjectRetainsHistoryWhenDestinationChanges(t *testing.T) {
	anthropicBlock := fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{
		anthropic.Name: &anthropic.CompactionMetadata{
			Block: json.RawMessage(`{"type":"compaction","content":"summary"}`),
			Beta:  "compact-2026-09-04",
		},
	}}
	openaiBlock := fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{
		openai.Name: &openai.ResponsesCompactionMetadata{
			Item: json.RawMessage(`{"type":"compaction","encrypted_content":"opaque"}`),
		},
	}}
	for _, tc := range []struct {
		destination string
		older       fantasy.ReasoningPart
		latest      fantasy.ReasoningPart
	}{
		{destination: anthropic.Name, older: anthropicBlock, latest: openaiBlock},
		{destination: openai.Name, older: openaiBlock, latest: anthropicBlock},
	} {
		t.Run(tc.destination, func(t *testing.T) {
			prompt := fantasy.Prompt{
				fantasy.NewUserMessage("original request"),
				{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
					tc.older, fantasy.TextPart{Text: "intervening answer"}, tc.latest,
				}},
				fantasy.NewUserMessage("continue"),
			}
			projected, found, err := Project(prompt, tc.destination)
			require.NoError(t, err)
			require.False(t, found)
			require.Equal(t, prompt, projected)
		})
	}
}

func TestProjectLeavesOrdinaryHistoryAloneAndRefusesBadBoundary(t *testing.T) {
	prompt := fantasy.Prompt{fantasy.NewUserMessage("keep me")}
	projected, found, err := Project(prompt, openai.Name)
	require.NoError(t, err)
	require.False(t, found)
	require.Equal(t, prompt, projected)
	prompt = append(prompt, fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
		fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{openai.Name: &openai.ResponsesCompactionMetadata{Item: json.RawMessage(`{`)}}},
	}})
	_, _, err = Project(prompt, openai.Name)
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
	view, found, err := Project(prompt, anthropic.Name)
	require.Error(t, err)
	require.False(t, found)
	require.Nil(t, view)
}
