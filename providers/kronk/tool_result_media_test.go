package kronk

import (
	"encoding/base64"
	"testing"

	"charm.land/fantasy"
	"github.com/ardanlabs/kronk/sdk/kronk/model"
	"github.com/stretchr/testify/require"
)

func TestDefaultToPrompt_ToolResultMedia(t *testing.T) {
	t.Parallel()

	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG fake"))
	wav := base64.StdEncoding.EncodeToString([]byte("RIFF fake wav"))
	media := func(id, mediaType, data, text string) fantasy.ToolResultPart {
		return fantasy.ToolResultPart{
			ToolCallID: id,
			Output: fantasy.ToolResultOutputContentMedia{
				Data:      data,
				MediaType: mediaType,
				Text:      text,
			},
		}
	}
	prompt := func(results ...fantasy.MessagePart) fantasy.Prompt {
		return fantasy.Prompt{
			{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
				fantasy.ToolCallPart{ToolCallID: "call_1", ToolName: "screenshot", Input: "{}"},
				fantasy.ToolCallPart{ToolCallID: "call_2", ToolName: "record", Input: "{}"},
			}},
			{Role: fantasy.MessageRoleTool, Content: results},
		}
	}

	t.Run("image is attached on the tool message", func(t *testing.T) {
		t.Parallel()

		messages, warnings := DefaultToPrompt(prompt(
			media("call_1", "image/png", png, "the screen"),
		), "", "")

		require.Empty(t, warnings)
		require.Len(t, messages, 2)
		require.Equal(t, "tool", messages[1]["role"])
		require.Equal(t, "call_1", messages[1]["tool_call_id"])
		parts, ok := messages[1]["content"].([]model.D)
		require.True(t, ok)
		require.Equal(t, []model.D{
			{
				"type": "image_url",
				"image_url": model.D{
					"url": "data:image/png;base64," + png,
				},
			},
			{"type": "text", "text": "the screen"},
		}, parts)
	})

	t.Run("image without text still describes the payload", func(t *testing.T) {
		t.Parallel()

		messages, warnings := DefaultToPrompt(prompt(
			media("call_1", "image/jpeg", png, ""),
		), "", "")

		require.Empty(t, warnings)
		parts, ok := messages[1]["content"].([]model.D)
		require.True(t, ok)
		require.Equal(t, "image_url", parts[0]["type"])
		require.Contains(t, parts[1]["text"], "image/jpeg")
	})

	t.Run("audio is attached on the tool message", func(t *testing.T) {
		t.Parallel()

		messages, warnings := DefaultToPrompt(prompt(
			media("call_2", "audio/wav", wav, ""),
		), "", "")

		require.Empty(t, warnings)
		parts := messages[1]["content"].([]model.D)
		require.Equal(t, []model.D{
			{
				"type": "input_audio",
				"input_audio": model.D{
					"data": "data:audio/wav;base64," + wav,
				},
			},
			{"type": "text", "text": "The tool returned audio/wav content."},
		}, parts)
	})

	t.Run("gif and webp are attached", func(t *testing.T) {
		t.Parallel()

		for _, mediaType := range []string{"image/gif", "image/webp"} {
			messages, warnings := DefaultToPrompt(prompt(
				media("call_1", mediaType, png, ""),
			), "", "")

			require.Empty(t, warnings)
			parts, ok := messages[1]["content"].([]model.D)
			require.True(t, ok)
			require.Equal(t, "image_url", parts[0]["type"])
			require.Equal(t, "data:"+mediaType+";base64,"+png, parts[0]["image_url"].(model.D)["url"])
		}
	})

	for _, mediaType := range []string{"image/svg+xml", "image/bmp", "image/tiff", "image/avif"} {
		t.Run(mediaType+" stays text and warns", func(t *testing.T) {
			t.Parallel()

			messages, warnings := DefaultToPrompt(prompt(
				media("call_1", mediaType, png, ""),
			), "", "")

			require.Len(t, warnings, 1)
			require.Contains(t, warnings[0].Message, mediaType)
			require.Len(t, messages, 2)
			require.Equal(t, "call_1", messages[1]["tool_call_id"])
			text, ok := messages[1]["content"].(string)
			require.True(t, ok)
			require.NotEmpty(t, text)
			require.Contains(t, text, mediaType)
		})
	}

	for name, result := range map[string]fantasy.ToolResultPart{
		"unsupported media type": media("call_1", "application/zip", png, ""),
		"invalid base64":         media("call_1", "image/png", "%%%", ""),
	} {
		t.Run(name+" still answers the call and warns", func(t *testing.T) {
			t.Parallel()

			messages, warnings := DefaultToPrompt(prompt(result), "", "")

			require.Len(t, warnings, 1)
			require.Len(t, messages, 2)
			require.Equal(t, "call_1", messages[1]["tool_call_id"])
			text, ok := messages[1]["content"].(string)
			require.True(t, ok)
			require.NotEmpty(t, text)
		})
	}
}

func TestDefaultToPrompt_ToolResultTextStaysString(t *testing.T) {
	t.Parallel()

	messages, warnings := DefaultToPrompt(fantasy.Prompt{
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
			fantasy.ToolResultPart{
				ToolCallID: "call_1",
				Output:     fantasy.ToolResultOutputContentText{Text: "42"},
			},
		}},
	}, "", "")

	require.Empty(t, warnings)
	require.Equal(t, "42", messages[0]["content"])
	require.Equal(t, "call_1", messages[0]["tool_call_id"])
}
