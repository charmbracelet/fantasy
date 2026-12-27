package openai

import (
	"encoding/json"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestToResponsesPrompt_PlainReasoningReplay(t *testing.T) {
	t.Parallel()

	prompt := fantasy.Prompt{
		testTextMessage(fantasy.MessageRoleUser, "Read notes.txt"),
		{
			Role: fantasy.MessageRoleAssistant,
			Content: []fantasy.MessagePart{
				fantasy.ReasoningPart{Text: "The user wants an answer."},
				fantasy.ToolCallPart{
					ToolCallID: "call_1",
					ToolName:   "view",
					Input:      `{"path":"notes.txt"}`,
				},
			},
		},
		testToolResultMessage("done"),
	}

	t.Run("replays plain reasoning text when store is disabled", func(t *testing.T) {
		t.Parallel()

		items, warnings := toResponsesPrompt(prompt, "developer", false)
		require.Empty(t, warnings)

		encoded, err := json.Marshal(items)
		require.NoError(t, err)

		var got []map[string]any
		require.NoError(t, json.Unmarshal(encoded, &got))

		var types []string
		for _, item := range got {
			itemType, _ := item["type"].(string)
			types = append(types, itemType)
		}
		require.Contains(t, types, "reasoning")

		reasoningIdx := -1
		callIdx := -1
		for i, item := range got {
			switch item["type"] {
			case "reasoning":
				reasoningIdx = i
				require.NotContains(t, item, "id")
				require.NotContains(t, item, "encrypted_content")
				require.Equal(t, []any{map[string]any{
					"type": "reasoning_text",
					"text": "The user wants an answer.",
				}}, item["content"])
			case "function_call":
				callIdx = i
			}
		}
		require.NotEqual(t, -1, reasoningIdx, "expected a replayed reasoning item")
		require.NotEqual(t, -1, callIdx, "expected the function call item")
		require.Less(t, reasoningIdx, callIdx, "reasoning item must come before the item that followed it")
	})

	t.Run("skips reasoning when store is enabled", func(t *testing.T) {
		t.Parallel()

		items, warnings := toResponsesPrompt(prompt, "developer", true)
		require.Empty(t, warnings)

		encoded, err := json.Marshal(items)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), `"type":"reasoning"`)
	})

	t.Run("skips encrypted reasoning when store is disabled", func(t *testing.T) {
		t.Parallel()

		encrypted := "encrypted-blob"
		encryptedPrompt := fantasy.Prompt{
			testTextMessage(fantasy.MessageRoleUser, "hello"),
			{
				Role: fantasy.MessageRoleAssistant,
				Content: []fantasy.MessagePart{
					fantasy.ReasoningPart{
						Text: "secret reasoning",
						ProviderOptions: fantasy.ProviderOptions{
							Name: &ResponsesReasoningMetadata{
								ItemID:           "rs_1",
								EncryptedContent: &encrypted,
							},
						},
					},
					fantasy.TextPart{Text: "hi"},
				},
			},
		}

		items, warnings := toResponsesPrompt(encryptedPrompt, "developer", false)
		require.Empty(t, warnings)

		encoded, err := json.Marshal(items)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), `"type":"reasoning"`)
	})

	t.Run("replays reasoning content metadata", func(t *testing.T) {
		t.Parallel()

		metadataPrompt := fantasy.Prompt{
			testTextMessage(fantasy.MessageRoleUser, "hello"),
			{
				Role: fantasy.MessageRoleAssistant,
				Content: []fantasy.MessagePart{
					fantasy.ReasoningPart{
						Text: "The user wants an answer.",
						ProviderOptions: fantasy.ProviderOptions{
							Name: &ResponsesReasoningMetadata{
								ItemID:  "rs_1",
								Content: []string{"The user wants ", "an answer."},
							},
						},
					},
					fantasy.TextPart{Text: "42"},
				},
			},
		}

		items, warnings := toResponsesPrompt(metadataPrompt, "developer", false)
		require.Empty(t, warnings)

		encoded, err := json.Marshal(items)
		require.NoError(t, err)

		var got []map[string]any
		require.NoError(t, json.Unmarshal(encoded, &got))

		found := false
		for _, item := range got {
			if item["type"] != "reasoning" {
				continue
			}
			found = true
			require.Equal(t, []any{
				map[string]any{"type": "reasoning_text", "text": "The user wants "},
				map[string]any{"type": "reasoning_text", "text": "an answer."},
			}, item["content"])
		}
		require.True(t, found, "expected a replayed reasoning item")
	})
}
