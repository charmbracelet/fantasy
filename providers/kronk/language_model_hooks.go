package kronk

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"strings"

	"charm.land/fantasy"
	"github.com/ardanlabs/kronk/sdk/kronk/model"
)

// LanguageModelPrepareCallFunc is a function that prepares the call for the language model.
type LanguageModelPrepareCallFunc func(lm fantasy.LanguageModel, d model.D, call fantasy.Call) ([]fantasy.CallWarning, error)

// LanguageModelMapFinishReasonFunc is a function that maps the finish reason for the language model.
type LanguageModelMapFinishReasonFunc func(finishReason string) fantasy.FinishReason

// LanguageModelToPromptFunc is a function that handles converting fantasy prompts to Kronk SDK messages.
type LanguageModelToPromptFunc func(prompt fantasy.Prompt, provider, modelID string) ([]model.D, []fantasy.CallWarning)

// DefaultPrepareCallFunc is the default implementation for preparing a call to the language model.
func DefaultPrepareCallFunc(_ fantasy.LanguageModel, d model.D, call fantasy.Call) ([]fantasy.CallWarning, error) {
	if call.ProviderOptions == nil {
		return nil, nil
	}

	var warnings []fantasy.CallWarning
	providerOptions := &ProviderOptions{}
	if v, ok := call.ProviderOptions[Name]; ok {
		providerOptions, ok = v.(*ProviderOptions)
		if !ok {
			return nil, &fantasy.Error{Title: "invalid argument", Message: "kronk provider options should be *kronk.ProviderOptions"}
		}
	}

	if providerOptions.AdaptivePDecay != nil {
		d["adaptive_p_decay"] = *providerOptions.AdaptivePDecay
	}

	if providerOptions.AdaptivePTarget != nil {
		d["adaptive_p_target"] = *providerOptions.AdaptivePTarget
	}

	if providerOptions.DryAllowedLen != nil {
		d["dry_allowed_length"] = *providerOptions.DryAllowedLen
	}

	if providerOptions.DryBase != nil {
		d["dry_base"] = *providerOptions.DryBase
	}

	if providerOptions.DryMultiplier != nil {
		d["dry_multiplier"] = *providerOptions.DryMultiplier
	}

	if providerOptions.DryPenaltyLast != nil {
		d["dry_penalty_last_n"] = *providerOptions.DryPenaltyLast
	}

	if providerOptions.Grammar != nil {
		d["grammar"] = *providerOptions.Grammar
	}

	if providerOptions.Logprobs != nil {
		d["logprobs"] = *providerOptions.Logprobs
	}

	if providerOptions.TopK != nil {
		d["top_k"] = *providerOptions.TopK
	}

	if providerOptions.RepeatPenalty != nil {
		d["repeat_penalty"] = *providerOptions.RepeatPenalty
	}

	if providerOptions.Seed != nil {
		d["seed"] = *providerOptions.Seed
	}

	if providerOptions.MinP != nil {
		d["min_p"] = *providerOptions.MinP
	}

	if providerOptions.NumPredict != nil {
		d["max_tokens"] = *providerOptions.NumPredict
	}

	if providerOptions.ReasoningEffort != nil {
		d["reasoning_effort"] = *providerOptions.ReasoningEffort
	}

	if providerOptions.RepeatLastN != nil {
		d["repeat_last_n"] = *providerOptions.RepeatLastN
	}

	if providerOptions.Stop != nil {
		d["stop"] = providerOptions.Stop
	}

	if providerOptions.Thinking != nil {
		d["enable_thinking"] = *providerOptions.Thinking
	}

	if providerOptions.TopLogprobs != nil {
		d["top_logprobs"] = *providerOptions.TopLogprobs
	}

	if providerOptions.XtcMinKeep != nil {
		d["xtc_min_keep"] = *providerOptions.XtcMinKeep
	}

	if providerOptions.XtcProbability != nil {
		d["xtc_probability"] = *providerOptions.XtcProbability
	}

	if providerOptions.XtcThreshold != nil {
		d["xtc_threshold"] = *providerOptions.XtcThreshold
	}

	return warnings, nil
}

// DefaultMapFinishReasonFunc is the default implementation for mapping finish reasons.
func DefaultMapFinishReasonFunc(finishReason string) fantasy.FinishReason {
	switch finishReason {
	case string(model.FinishReasonStop):
		return fantasy.FinishReasonStop

	case string(model.FinishReasonLength):
		return fantasy.FinishReasonLength

	case string(model.FinishReasonTool):
		return fantasy.FinishReasonToolCalls

	case string(model.FinishReasonError):
		return fantasy.FinishReasonError

	default:
		return fantasy.FinishReasonUnknown
	}
}

// DefaultToPrompt is the default implementation for converting fantasy prompts to Kronk SDK messages.
func DefaultToPrompt(prompt fantasy.Prompt, _ string, _ string) ([]model.D, []fantasy.CallWarning) {
	var messages []model.D
	var warnings []fantasy.CallWarning

	for _, msg := range prompt {
		switch msg.Role {
		case fantasy.MessageRoleSystem:
			for _, c := range msg.Content {
				if c.GetType() == fantasy.ContentTypeText {
					textPart, ok := fantasy.AsMessagePart[fantasy.TextPart](c)
					if !ok {
						warnings = append(warnings, fantasy.CallWarning{
							Type:    fantasy.CallWarningTypeOther,
							Message: "system message text part does not have the right type",
						})

						continue
					}

					messages = append(messages, model.TextMessage(model.RoleSystem, textPart.Text))
				}
			}

		case fantasy.MessageRoleUser:
			var content []model.D
			for _, c := range msg.Content {
				switch c.GetType() {
				case fantasy.ContentTypeText:
					textPart, ok := fantasy.AsMessagePart[fantasy.TextPart](c)
					if !ok {
						warnings = append(warnings, fantasy.CallWarning{
							Type:    fantasy.CallWarningTypeOther,
							Message: "user message text part does not have the right type",
						})

						continue
					}

					content = append(content, model.D{
						"type": "text",
						"text": textPart.Text,
					})

				case fantasy.ContentTypeFile:
					filePart, ok := fantasy.AsMessagePart[fantasy.FilePart](c)
					if !ok {
						warnings = append(warnings, fantasy.CallWarning{
							Type:    fantasy.CallWarningTypeOther,
							Message: "user message file part does not have the right type",
						})

						continue
					}

					switch {
					case strings.HasPrefix(filePart.MediaType, "image/"):
						base64Encoded := base64.StdEncoding.EncodeToString(filePart.Data)
						data := "data:" + filePart.MediaType + ";base64," + base64Encoded
						content = append(content, model.D{
							"type": "image_url",
							"image_url": model.D{
								"url": data,
							},
						})

					default:
						warnings = append(warnings, fantasy.CallWarning{
							Type:    fantasy.CallWarningTypeOther,
							Message: fmt.Sprintf("file part media type %s not supported", filePart.MediaType),
						})
					}
				}
			}

			switch {
			case len(content) == 1 && content[0]["type"] == "text":
				messages = append(messages, model.TextMessage(model.RoleUser, content[0]["text"].(string)))

			case len(content) > 0:
				messages = append(messages, model.D{
					"role":    model.RoleUser,
					"content": content,
				})
			}

		case fantasy.MessageRoleAssistant:
			var textContent string
			var toolCalls []model.D

			for _, c := range msg.Content {
				switch c.GetType() {
				case fantasy.ContentTypeText:
					textPart, ok := fantasy.AsMessagePart[fantasy.TextPart](c)
					if !ok {
						warnings = append(warnings, fantasy.CallWarning{
							Type:    fantasy.CallWarningTypeOther,
							Message: "assistant message text part does not have the right type",
						})

						continue
					}

					textContent += textPart.Text

				case fantasy.ContentTypeToolCall:
					toolCallPart, ok := fantasy.AsMessagePart[fantasy.ToolCallPart](c)
					if !ok {
						warnings = append(warnings, fantasy.CallWarning{
							Type:    fantasy.CallWarningTypeOther,
							Message: "assistant message tool part does not have the right type",
						})

						continue
					}

					toolCalls = append(toolCalls, model.D{
						"id":   toolCallPart.ToolCallID,
						"type": "function",
						"function": model.D{
							"name":      toolCallPart.ToolName,
							"arguments": toolCallPart.Input,
						},
					})
				}
			}

			assistantMsg := model.D{
				"role": model.RoleAssistant,
			}

			if textContent != "" {
				assistantMsg["content"] = textContent
			}

			if len(toolCalls) > 0 {
				assistantMsg["tool_calls"] = toolCalls
			}

			if textContent != "" || len(toolCalls) > 0 {
				messages = append(messages, assistantMsg)
			}

		case fantasy.MessageRoleTool:
			for _, c := range msg.Content {
				if c.GetType() != fantasy.ContentTypeToolResult {
					warnings = append(warnings, fantasy.CallWarning{
						Type:    fantasy.CallWarningTypeOther,
						Message: "tool message can only have tool result content",
					})

					continue
				}

				toolResultPart, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](c)
				if !ok {
					warnings = append(warnings, fantasy.CallWarning{
						Type:    fantasy.CallWarningTypeOther,
						Message: "tool message result part does not have the right type",
					})

					continue
				}

				var resultContent any = ""
				switch toolResultPart.Output.GetType() {
				case fantasy.ToolResultContentTypeText:
					output, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](toolResultPart.Output)
					if ok {
						resultContent = output.Text
					}

				case fantasy.ToolResultContentTypeError:
					output, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentError](toolResultPart.Output)
					if ok {
						resultContent = output.Error.Error()
					}

				case fantasy.ToolResultContentTypeMedia:
					output, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentMedia](toolResultPart.Output)
					if ok {
						var warning *fantasy.CallWarning
						resultContent, warning = toolResultMediaContent(output)
						if warning != nil {
							warnings = append(warnings, *warning)
						}
					}
				}

				messages = append(messages, model.D{
					"role":         "tool",
					"content":      resultContent,
					"tool_call_id": toolResultPart.ToolCallID,
				})
			}
		}
	}

	return messages, warnings
}

// toolResultMediaContent maps a media tool result onto Kronk message content.
//
// Kronk keeps the tool role and tool_call_id, and turns OpenAI content parts
// into the bytes the model sees. The media part comes first, matching
// ImageMessage and AudioMessage. The text part carries the tool's own text
// or a short description of the payload.
func toolResultMediaContent(output fantasy.ToolResultOutputContentMedia) (any, *fantasy.CallWarning) {
	part, warning := toolResultMediaPart(output)
	if part == nil {
		return cmp.Or(output.Text, fmt.Sprintf("The tool returned %s content, which cannot be displayed.", output.MediaType)), warning
	}

	text := cmp.Or(output.Text, fmt.Sprintf("The tool returned %s content.", output.MediaType))
	return []model.D{
		part,
		{
			"type": "text",
			"text": text,
		},
	}, nil
}

// toolResultMediaPart builds the OpenAI content part Kronk accepts for this
// media, or a warning when the payload cannot be sent.
func toolResultMediaPart(output fantasy.ToolResultOutputContentMedia) (model.D, *fantasy.CallWarning) {
	warn := func(message string) (model.D, *fantasy.CallWarning) {
		return nil, &fantasy.CallWarning{
			Type:    fantasy.CallWarningTypeOther,
			Message: message,
		}
	}

	if output.Data == "" {
		return warn("tool result media is not valid base64")
	}
	if _, err := base64.StdEncoding.DecodeString(output.Data); err != nil {
		return warn("tool result media is not valid base64")
	}

	dataURL := "data:" + output.MediaType + ";base64," + output.Data
	// decodeMediaData accepts only JPEG, PNG, GIF, and WEBP bytes. Any other
	// image/* fails the whole request, so those stay text with a warning.
	switch {
	case output.MediaType == "image/jpeg",
		output.MediaType == "image/png",
		output.MediaType == "image/gif",
		output.MediaType == "image/webp":
		return model.D{
			"type": "image_url",
			"image_url": model.D{
				"url": dataURL,
			},
		}, nil
	case output.MediaType == "audio/wav",
		output.MediaType == "audio/mpeg",
		output.MediaType == "audio/mp3",
		output.MediaType == "audio/ogg",
		output.MediaType == "audio/flac":
		return model.D{
			"type": "input_audio",
			"input_audio": model.D{
				"data": dataURL,
			},
		}, nil
	default:
		return warn(fmt.Sprintf("tool result media type %s not supported, sending text only", output.MediaType))
	}
}
