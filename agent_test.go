package fantasy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// Mock tool for testing
type mockTool struct {
	name            string
	providerOptions ProviderOptions
	description     string
	parameters      map[string]any
	required        []string
	executeFunc     func(ctx context.Context, call ToolCall) (ToolResponse, error)
}

func (m *mockTool) SetProviderOptions(opts ProviderOptions) {
	m.providerOptions = opts
}

func (m *mockTool) ProviderOptions() ProviderOptions {
	return m.providerOptions
}

func (m *mockTool) Info() ToolInfo {
	return ToolInfo{
		Name:        m.name,
		Description: m.description,
		Parameters:  m.parameters,
		Required:    m.required,
	}
}

func (m *mockTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	if m.executeFunc != nil {
		return m.executeFunc(ctx, call)
	}
	return ToolResponse{Content: "mock result", IsError: false}, nil
}

// Mock language model for testing
type mockLanguageModel struct {
	generateFunc func(ctx context.Context, call Call) (*Response, error)
	streamFunc   func(ctx context.Context, call Call) (StreamResponse, error)
}

func (m *mockLanguageModel) Generate(ctx context.Context, call Call) (*Response, error) {
	if m.generateFunc != nil {
		return m.generateFunc(ctx, call)
	}
	return &Response{
		Content: []Content{
			TextContent{Text: "Hello, world!"},
		},
		Usage: Usage{
			InputTokens:  3,
			OutputTokens: 10,
			TotalTokens:  13,
		},
		FinishReason: FinishReasonStop,
	}, nil
}

func (m *mockLanguageModel) Stream(ctx context.Context, call Call) (StreamResponse, error) {
	if m.streamFunc != nil {
		return m.streamFunc(ctx, call)
	}
	return nil, fmt.Errorf("mock stream not implemented")
}

func (m *mockLanguageModel) Provider() string {
	return "mock-provider"
}

func (m *mockLanguageModel) Model() string {
	return "mock-model"
}

func (m *mockLanguageModel) GenerateObject(ctx context.Context, call ObjectCall) (*ObjectResponse, error) {
	return nil, fmt.Errorf("mock GenerateObject not implemented")
}

func (m *mockLanguageModel) StreamObject(ctx context.Context, call ObjectCall) (ObjectStreamResponse, error) {
	return nil, fmt.Errorf("mock StreamObject not implemented")
}

// Test result.content - comprehensive content types (matches TS test)
func TestAgent_Generate_ResultContent_AllTypes(t *testing.T) {
	t.Parallel()

	// Create a type-safe tool using the new API
	type TestInput struct {
		Value string `json:"value" description:"Test value"`
	}

	tool1 := NewAgentTool(
		"tool1",
		"Test tool",
		func(ctx context.Context, input TestInput, _ ToolCall) (ToolResponse, error) {
			require.Equal(t, "value", input.Value)
			return ToolResponse{Content: "result1", IsError: false}, nil
		},
	)

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			return &Response{
				Content: []Content{
					TextContent{Text: "Hello, world!"},
					SourceContent{
						ID:         "123",
						URL:        "https://example.com",
						Title:      "Example",
						SourceType: SourceTypeURL,
					},
					FileContent{
						Data:      []byte{1, 2, 3},
						MediaType: "image/png",
					},
					ReasoningContent{
						Text: "I will open the conversation with witty banter.",
					},
					ToolCallContent{
						ToolCallID: "call-1",
						ToolName:   "tool1",
						Input:      `{"value":"value"}`,
					},
					TextContent{Text: "More text"},
				},
				Usage: Usage{
					InputTokens:  3,
					OutputTokens: 10,
					TotalTokens:  13,
				},
				FinishReason: FinishReasonStop, // Note: FinishReasonStop, not ToolCalls
			}, nil
		},
	}

	agent := NewAgent(model, WithTools(tool1))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "prompt",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Steps, 1) // Single step like TypeScript

	// Check final response content includes tool result
	require.Len(t, result.Response.Content, 7) // original 6 + 1 tool result

	// Verify each content type in order
	textContent, ok := AsContentType[TextContent](result.Response.Content[0])
	require.True(t, ok)
	require.Equal(t, "Hello, world!", textContent.Text)

	sourceContent, ok := AsContentType[SourceContent](result.Response.Content[1])
	require.True(t, ok)
	require.Equal(t, "123", sourceContent.ID)

	fileContent, ok := AsContentType[FileContent](result.Response.Content[2])
	require.True(t, ok)
	require.Equal(t, []byte{1, 2, 3}, fileContent.Data)

	reasoningContent, ok := AsContentType[ReasoningContent](result.Response.Content[3])
	require.True(t, ok)
	require.Equal(t, "I will open the conversation with witty banter.", reasoningContent.Text)

	toolCallContent, ok := AsContentType[ToolCallContent](result.Response.Content[4])
	require.True(t, ok)
	require.Equal(t, "call-1", toolCallContent.ToolCallID)

	moreTextContent, ok := AsContentType[TextContent](result.Response.Content[5])
	require.True(t, ok)
	require.Equal(t, "More text", moreTextContent.Text)

	// Tool result should be appended
	toolResultContent, ok := AsContentType[ToolResultContent](result.Response.Content[6])
	require.True(t, ok)
	require.Equal(t, "call-1", toolResultContent.ToolCallID)
	require.Equal(t, "tool1", toolResultContent.ToolName)
}

// Test result.text extraction
func TestAgent_Generate_ResultText(t *testing.T) {
	t.Parallel()

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			return &Response{
				Content: []Content{
					TextContent{Text: "Hello, world!"},
				},
				Usage: Usage{
					InputTokens:  3,
					OutputTokens: 10,
					TotalTokens:  13,
				},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model)
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "prompt",
	})

	require.NoError(t, err)
	require.NotNil(t, result)

	// Test text extraction from content
	text := result.Response.Content.Text()
	require.Equal(t, "Hello, world!", text)
}

// Test result.toolCalls extraction (matches TS test exactly)
func TestAgent_Generate_ResultToolCalls(t *testing.T) {
	t.Parallel()

	// Create type-safe tools using the new API
	type Tool1Input struct {
		Value string `json:"value" description:"Test value"`
	}

	type Tool2Input struct {
		SomethingElse string `json:"somethingElse" description:"Another test value"`
	}

	tool1 := NewAgentTool(
		"tool1",
		"Test tool 1",
		func(ctx context.Context, input Tool1Input, _ ToolCall) (ToolResponse, error) {
			return ToolResponse{Content: "result1", IsError: false}, nil
		},
	)

	tool2 := NewAgentTool(
		"tool2",
		"Test tool 2",
		func(ctx context.Context, input Tool2Input, _ ToolCall) (ToolResponse, error) {
			return ToolResponse{Content: "result2", IsError: false}, nil
		},
	)

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			// Verify tools are passed correctly
			require.Len(t, call.Tools, 2)
			require.Equal(t, ToolChoiceAuto, *call.ToolChoice) // Should be auto, not required

			// Verify prompt structure
			require.Len(t, call.Prompt, 1)
			require.Equal(t, MessageRoleUser, call.Prompt[0].Role)

			return &Response{
				Content: []Content{
					ToolCallContent{
						ToolCallID: "call-1",
						ToolName:   "tool1",
						Input:      `{"value":"value"}`,
					},
				},
				Usage: Usage{
					InputTokens:  3,
					OutputTokens: 10,
					TotalTokens:  13,
				},
				FinishReason: FinishReasonStop, // Note: Stop, not ToolCalls
			}, nil
		},
	}

	agent := NewAgent(model, WithTools(tool1, tool2))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test-input",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Steps, 1) // Single step

	// Extract tool calls from final response (should be empty since tools don't execute)
	var toolCalls []ToolCallContent
	for _, content := range result.Response.Content {
		if toolCall, ok := AsContentType[ToolCallContent](content); ok {
			toolCalls = append(toolCalls, toolCall)
		}
	}

	require.Len(t, toolCalls, 1)
	require.Equal(t, "call-1", toolCalls[0].ToolCallID)
	require.Equal(t, "tool1", toolCalls[0].ToolName)

	// Parse and verify input
	var input map[string]any
	err = json.Unmarshal([]byte(toolCalls[0].Input), &input)
	require.NoError(t, err)
	require.Equal(t, "value", input["value"])
}

// Test result.toolResults extraction (matches TS test exactly)
func TestAgent_Generate_ResultToolResults(t *testing.T) {
	t.Parallel()

	// Create type-safe tool using the new API
	type TestInput struct {
		Value string `json:"value" description:"Test value"`
	}

	tool1 := NewAgentTool(
		"tool1",
		"Test tool",
		func(ctx context.Context, input TestInput, _ ToolCall) (ToolResponse, error) {
			require.Equal(t, "value", input.Value)
			return ToolResponse{Content: "result1", IsError: false}, nil
		},
	)

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			// Verify tools and tool choice
			require.Len(t, call.Tools, 1)
			require.Equal(t, ToolChoiceAuto, *call.ToolChoice)

			// Verify prompt
			require.Len(t, call.Prompt, 1)
			require.Equal(t, MessageRoleUser, call.Prompt[0].Role)

			return &Response{
				Content: []Content{
					ToolCallContent{
						ToolCallID: "call-1",
						ToolName:   "tool1",
						Input:      `{"value":"value"}`,
					},
				},
				Usage: Usage{
					InputTokens:  3,
					OutputTokens: 10,
					TotalTokens:  13,
				},
				FinishReason: FinishReasonStop, // Note: Stop, not ToolCalls
			}, nil
		},
	}

	agent := NewAgent(model, WithTools(tool1))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test-input",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Steps, 1) // Single step

	// Extract tool results from final response
	var toolResults []ToolResultContent
	for _, content := range result.Response.Content {
		if toolResult, ok := AsContentType[ToolResultContent](content); ok {
			toolResults = append(toolResults, toolResult)
		}
	}

	require.Len(t, toolResults, 1)
	require.Equal(t, "call-1", toolResults[0].ToolCallID)
	require.Equal(t, "tool1", toolResults[0].ToolName)

	// Verify result content
	textResult, ok := toolResults[0].Result.(ToolResultOutputContentText)
	require.True(t, ok)
	require.Equal(t, "result1", textResult.Text)
}

// Test multi-step scenario (matches TS "2 steps: initial, tool-result" test)
func TestAgent_Generate_MultipleSteps(t *testing.T) {
	t.Parallel()

	// Create type-safe tool using the new API
	type TestInput struct {
		Value string `json:"value" description:"Test value"`
	}

	tool1 := NewAgentTool(
		"tool1",
		"Test tool",
		func(ctx context.Context, input TestInput, _ ToolCall) (ToolResponse, error) {
			require.Equal(t, "value", input.Value)
			return ToolResponse{Content: "result1", IsError: false}, nil
		},
	)

	callCount := 0
	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			callCount++
			switch callCount {
			case 1:
				// First call - return tool call with FinishReasonToolCalls
				return &Response{
					Content: []Content{
						ToolCallContent{
							ToolCallID: "call-1",
							ToolName:   "tool1",
							Input:      `{"value":"value"}`,
						},
					},
					Usage: Usage{
						InputTokens:  10,
						OutputTokens: 5,
						TotalTokens:  15,
					},
					FinishReason: FinishReasonToolCalls, // This triggers multi-step
				}, nil
			case 2:
				// Second call - return final text
				return &Response{
					Content: []Content{
						TextContent{Text: "Hello, world!"},
					},
					Usage: Usage{
						InputTokens:  3,
						OutputTokens: 10,
						TotalTokens:  13,
					},
					FinishReason: FinishReasonStop,
				}, nil
			default:
				t.Fatalf("Unexpected call count: %d", callCount)
				return nil, nil
			}
		},
	}

	agent := NewAgent(model, WithTools(tool1))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test-input",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Steps, 2)

	// Check total usage sums both steps
	require.Equal(t, int64(13), result.TotalUsage.InputTokens)  // 10 + 3
	require.Equal(t, int64(15), result.TotalUsage.OutputTokens) // 5 + 10
	require.Equal(t, int64(28), result.TotalUsage.TotalTokens)  // 15 + 13

	// Final response should be from last step
	require.Len(t, result.Response.Content, 1)
	textContent, ok := AsContentType[TextContent](result.Response.Content[0])
	require.True(t, ok)
	require.Equal(t, "Hello, world!", textContent.Text)

	// result.toolCalls should be empty (from last step)
	var toolCalls []ToolCallContent
	for _, content := range result.Response.Content {
		if _, ok := AsContentType[ToolCallContent](content); ok {
			toolCalls = append(toolCalls, content.(ToolCallContent))
		}
	}
	require.Len(t, toolCalls, 0)

	// result.toolResults should be empty (from last step)
	var toolResults []ToolResultContent
	for _, content := range result.Response.Content {
		if _, ok := AsContentType[ToolResultContent](content); ok {
			toolResults = append(toolResults, content.(ToolResultContent))
		}
	}
	require.Len(t, toolResults, 0)
}

// Test basic text generation
func TestAgent_Generate_BasicText(t *testing.T) {
	t.Parallel()

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			return &Response{
				Content: []Content{
					TextContent{Text: "Hello, world!"},
				},
				Usage: Usage{
					InputTokens:  3,
					OutputTokens: 10,
					TotalTokens:  13,
				},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model)
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test prompt",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Steps, 1)

	// Check final response
	require.Len(t, result.Response.Content, 1)
	textContent, ok := AsContentType[TextContent](result.Response.Content[0])
	require.True(t, ok)
	require.Equal(t, "Hello, world!", textContent.Text)

	// Check usage
	require.Equal(t, int64(3), result.Response.Usage.InputTokens)
	require.Equal(t, int64(10), result.Response.Usage.OutputTokens)
	require.Equal(t, int64(13), result.Response.Usage.TotalTokens)

	// Check total usage
	require.Equal(t, int64(3), result.TotalUsage.InputTokens)
	require.Equal(t, int64(10), result.TotalUsage.OutputTokens)
	require.Equal(t, int64(13), result.TotalUsage.TotalTokens)
}

// Test empty prompt validation
func TestAgent_Generate_EmptyPrompt(t *testing.T) {
	t.Parallel()

	model := &mockLanguageModel{}
	agent := NewAgent(model)

	t.Run("fails without messages", func(t *testing.T) {
		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "",
		})
		require.Error(t, err)
		require.Nil(t, result)
		require.Contains(t, err.Error(), "prompt can't be empty when there are no messages")
	})

	t.Run("fails with files even if messages exist", func(t *testing.T) {
		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "",
			Messages: []Message{
				{Role: MessageRoleUser, Content: []MessagePart{TextPart{Text: "hello"}}},
			},
			Files: []FilePart{{Filename: "test.txt", Data: []byte("test"), MediaType: "text/plain"}},
		})
		require.Error(t, err)
		require.Nil(t, result)
		require.Contains(t, err.Error(), "prompt can't be empty when there are files")
	})

	t.Run("fails when last message is assistant", func(t *testing.T) {
		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "",
			Messages: []Message{
				{Role: MessageRoleUser, Content: []MessagePart{TextPart{Text: "hello"}}},
				{Role: MessageRoleAssistant, Content: []MessagePart{TextPart{Text: "hi there"}}},
			},
		})
		require.Error(t, err)
		require.Nil(t, result)
		require.Contains(t, err.Error(), "prompt can't be empty when the last message is not a user or tool message")
	})

	t.Run("succeeds when last message is user", func(t *testing.T) {
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content:      []Content{TextContent{Text: "response"}},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}
		agent := NewAgent(model)

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "",
			Messages: []Message{
				{Role: MessageRoleUser, Content: []MessagePart{TextPart{Text: "hello"}}},
			},
		})
		require.NoError(t, err)
		require.NotNil(t, result)
	})

	t.Run("succeeds when last message is tool", func(t *testing.T) {
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content:      []Content{TextContent{Text: "response"}},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}
		agent := NewAgent(model)

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "",
			Messages: []Message{
				{Role: MessageRoleUser, Content: []MessagePart{TextPart{Text: "hello"}}},
				{Role: MessageRoleAssistant, Content: []MessagePart{ToolCallPart{ToolCallID: "call_1", ToolName: "test"}}},
				{Role: MessageRoleTool, Content: []MessagePart{ToolResultPart{ToolCallID: "call_1", Output: ToolResultOutputContentText{Text: "result"}}}},
			},
		})
		require.NoError(t, err)
		require.NotNil(t, result)
	})
}

// Test with system prompt
func TestAgent_Generate_WithSystemPrompt(t *testing.T) {
	t.Parallel()

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			// Verify system message is included
			require.Len(t, call.Prompt, 2) // system + user
			require.Equal(t, MessageRoleSystem, call.Prompt[0].Role)
			require.Equal(t, MessageRoleUser, call.Prompt[1].Role)

			systemPart, ok := call.Prompt[0].Content[0].(TextPart)
			require.True(t, ok)
			require.Equal(t, "You are a helpful assistant", systemPart.Text)

			return &Response{
				Content: []Content{
					TextContent{Text: "Hello, world!"},
				},
				Usage: Usage{
					InputTokens:  3,
					OutputTokens: 10,
					TotalTokens:  13,
				},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithSystemPrompt("You are a helpful assistant"))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test prompt",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
}

// Test options.activeTools filtering
func TestAgent_Generate_OptionsActiveTools(t *testing.T) {
	t.Parallel()

	tool1 := &mockTool{
		name:        "tool1",
		description: "Test tool 1",
		parameters: map[string]any{
			"value": map[string]any{"type": "string"},
		},
		required: []string{"value"},
	}

	tool2 := &mockTool{
		name:        "tool2",
		description: "Test tool 2",
		parameters: map[string]any{
			"value": map[string]any{"type": "string"},
		},
		required: []string{"value"},
	}

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			// Verify only tool1 is available
			require.Len(t, call.Tools, 1)
			functionTool, ok := call.Tools[0].(FunctionTool)
			require.True(t, ok)
			require.Equal(t, "tool1", functionTool.Name)

			return &Response{
				Content: []Content{
					TextContent{Text: "Hello, world!"},
				},
				Usage: Usage{
					InputTokens:  3,
					OutputTokens: 10,
					TotalTokens:  13,
				},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithTools(tool1, tool2))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt:      "test-input",
		ActiveTools: []string{"tool1"}, // Only tool1 should be active
	})

	require.NoError(t, err)
	require.NotNil(t, result)
}

func TestAgent_Generate_OptionsActiveTools_WithProviderDefinedTools(t *testing.T) {
	t.Parallel()

	tool1 := &mockTool{
		name:        "tool1",
		description: "Test tool 1",
		parameters: map[string]any{
			"value": map[string]any{"type": "string"},
		},
		required: []string{"value"},
	}

	providerTool1 := ProviderDefinedTool{ID: "provider.web_search", Name: "web_search"}
	providerTool2 := ProviderDefinedTool{ID: "provider.code_execution", Name: "code_execution"}

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			require.Len(t, call.Tools, 2)

			functionTool, ok := call.Tools[0].(FunctionTool)
			require.True(t, ok)
			require.Equal(t, "tool1", functionTool.Name)

			providerTool, ok := call.Tools[1].(ProviderDefinedTool)
			require.True(t, ok)
			require.Equal(t, "web_search", providerTool.Name)

			return &Response{
				Content: []Content{
					TextContent{Text: "Hello, world!"},
				},
				Usage: Usage{
					InputTokens:  3,
					OutputTokens: 10,
					TotalTokens:  13,
				},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithTools(tool1), WithProviderDefinedTools(providerTool1, providerTool2))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt:      "test-input",
		ActiveTools: []string{"tool1", "web_search"}, // Only tool1 and web_search should be active
	})

	require.NoError(t, err)
	require.NotNil(t, result)
}

func TestResponseContent_Getters(t *testing.T) {
	t.Parallel()

	// Create test content with all types
	content := ResponseContent{
		TextContent{Text: "Hello world"},
		ReasoningContent{Text: "Let me think..."},
		FileContent{Data: []byte("file data"), MediaType: "text/plain"},
		SourceContent{SourceType: SourceTypeURL, URL: "https://example.com", Title: "Example"},
		ToolCallContent{ToolCallID: "call1", ToolName: "test_tool", Input: `{"arg": "value"}`},
		ToolResultContent{ToolCallID: "call1", ToolName: "test_tool", Result: ToolResultOutputContentText{Text: "result"}},
	}

	// Test Text()
	require.Equal(t, "Hello world", content.Text())

	// Test Reasoning()
	reasoning := content.Reasoning()
	require.Len(t, reasoning, 1)
	require.Equal(t, "Let me think...", reasoning[0].Text)

	// Test ReasoningText()
	require.Equal(t, "Let me think...", content.ReasoningText())

	// Test Files()
	files := content.Files()
	require.Len(t, files, 1)
	require.Equal(t, "text/plain", files[0].MediaType)
	require.Equal(t, []byte("file data"), files[0].Data)

	// Test Sources()
	sources := content.Sources()
	require.Len(t, sources, 1)
	require.Equal(t, SourceTypeURL, sources[0].SourceType)
	require.Equal(t, "https://example.com", sources[0].URL)
	require.Equal(t, "Example", sources[0].Title)

	// Test ToolCalls()
	toolCalls := content.ToolCalls()
	require.Len(t, toolCalls, 1)
	require.Equal(t, "call1", toolCalls[0].ToolCallID)
	require.Equal(t, "test_tool", toolCalls[0].ToolName)
	require.Equal(t, `{"arg": "value"}`, toolCalls[0].Input)

	// Test ToolResults()
	toolResults := content.ToolResults()
	require.Len(t, toolResults, 1)
	require.Equal(t, "call1", toolResults[0].ToolCallID)
	require.Equal(t, "test_tool", toolResults[0].ToolName)
	result, ok := AsToolResultOutputType[ToolResultOutputContentText](toolResults[0].Result)
	require.True(t, ok)
	require.Equal(t, "result", result.Text)
}

func TestResponseContent_Getters_Empty(t *testing.T) {
	t.Parallel()

	// Test with empty content
	content := ResponseContent{}

	require.Equal(t, "", content.Text())
	require.Equal(t, "", content.ReasoningText())
	require.Empty(t, content.Reasoning())
	require.Empty(t, content.Files())
	require.Empty(t, content.Sources())
	require.Empty(t, content.ToolCalls())
	require.Empty(t, content.ToolResults())
}

func TestResponseContent_Getters_MultipleItems(t *testing.T) {
	t.Parallel()

	// Test with multiple items of same type
	content := ResponseContent{
		ReasoningContent{Text: "First thought"},
		ReasoningContent{Text: "Second thought"},
		FileContent{Data: []byte("file1"), MediaType: "text/plain"},
		FileContent{Data: []byte("file2"), MediaType: "image/png"},
	}

	// Test multiple reasoning
	reasoning := content.Reasoning()
	require.Len(t, reasoning, 2)
	require.Equal(t, "First thought", reasoning[0].Text)
	require.Equal(t, "Second thought", reasoning[1].Text)

	// Test concatenated reasoning text
	require.Equal(t, "First thoughtSecond thought", content.ReasoningText())

	// Test multiple files
	files := content.Files()
	require.Len(t, files, 2)
	require.Equal(t, "text/plain", files[0].MediaType)
	require.Equal(t, "image/png", files[1].MediaType)
}

func TestHasNonBlankText(t *testing.T) {
	t.Parallel()

	t.Run("single text block", func(t *testing.T) {
		content := ResponseContent{TextContent{Text: "hello"}}
		require.True(t, hasNonBlankText(content))
	})

	t.Run("text among tool calls", func(t *testing.T) {
		content := ResponseContent{
			TextContent{Text: "preamble"},
			ToolCallContent{ToolCallID: "c1", ToolName: "t", Input: "{}"},
			TextContent{Text: "final answer"},
		}
		require.True(t, hasNonBlankText(content))
	})

	t.Run("whitespace-only is blank", func(t *testing.T) {
		content := ResponseContent{
			TextContent{Text: "   "},
		}
		require.False(t, hasNonBlankText(content))
	})

	t.Run("mixed whitespace and real text", func(t *testing.T) {
		content := ResponseContent{
			TextContent{Text: "   "},
			TextContent{Text: "real"},
		}
		require.True(t, hasNonBlankText(content))
	})

	t.Run("empty content", func(t *testing.T) {
		require.False(t, hasNonBlankText(ResponseContent{}))
	})

	t.Run("no text blocks", func(t *testing.T) {
		content := ResponseContent{
			ToolCallContent{ToolCallID: "c1", ToolName: "t", Input: "{}"},
		}
		require.False(t, hasNonBlankText(content))
	})
}

func TestFinalResponse(t *testing.T) {
	t.Parallel()

	t.Run("last step has text", func(t *testing.T) {
		steps := []StepResult{
			{Response: Response{Content: ResponseContent{TextContent{Text: "earlier"}}}},
			{Response: Response{Content: ResponseContent{TextContent{Text: "final"}}}},
		}
		resp := finalResponse(steps)
		require.Equal(t, "final", resp.Content.Text())
	})

	t.Run("last step tool-only falls back to earlier text", func(t *testing.T) {
		steps := []StepResult{
			{Response: Response{Content: ResponseContent{TextContent{Text: "has text"}}}},
			{Response: Response{Content: ResponseContent{
				ToolCallContent{ToolCallID: "c1", ToolName: "t", Input: "{}"},
			}}},
		}
		resp := finalResponse(steps)
		require.Equal(t, "has text", resp.Content.Text())
	})

	t.Run("all steps tool-only returns last", func(t *testing.T) {
		steps := []StepResult{
			{Response: Response{Content: ResponseContent{
				ToolCallContent{ToolCallID: "c1", ToolName: "t1", Input: "{}"},
			}}},
			{Response: Response{Content: ResponseContent{
				ToolCallContent{ToolCallID: "c2", ToolName: "t2", Input: "{}"},
			}}},
		}
		resp := finalResponse(steps)
		toolCalls := resp.Content.ToolCalls()
		require.Len(t, toolCalls, 1)
		require.Equal(t, "c2", toolCalls[0].ToolCallID)
	})

	t.Run("empty steps", func(t *testing.T) {
		resp := finalResponse(nil)
		require.Equal(t, "", resp.Content.Text())
	})

	t.Run("single step with text", func(t *testing.T) {
		steps := []StepResult{
			{Response: Response{Content: ResponseContent{TextContent{Text: "only"}}}},
		}
		resp := finalResponse(steps)
		require.Equal(t, "only", resp.Content.Text())
	})

	t.Run("skips whitespace-only steps", func(t *testing.T) {
		steps := []StepResult{
			{Response: Response{Content: ResponseContent{TextContent{Text: "real"}}}},
			{Response: Response{Content: ResponseContent{TextContent{Text: "   "}}}},
		}
		resp := finalResponse(steps)
		require.Equal(t, "real", resp.Content.Text())
	})
}

func TestAgent_Generate_ToolOnlyFinalStep_PreservesEarlierText(t *testing.T) {
	t.Parallel()

	type TestInput struct {
		Value string `json:"value" description:"Test value"`
	}

	tool := NewAgentTool(
		"mytool",
		"A test tool",
		func(ctx context.Context, input TestInput, _ ToolCall) (ToolResponse, error) {
			return ToolResponse{Content: "done", IsError: false}, nil
		},
	)

	callCount := 0
	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			callCount++
			switch callCount {
			case 1:
				// First step: text + tool call (model explains then acts).
				return &Response{
					Content: []Content{
						TextContent{Text: "Let me check that."},
						ToolCallContent{
							ToolCallID: "call-1",
							ToolName:   "mytool",
							Input:      `{"value":"x"}`,
						},
					},
					FinishReason: FinishReasonToolCalls,
				}, nil
			case 2:
				// Second step: tool result only, no text. Model stops here.
				return &Response{
					Content:      []Content{},
					FinishReason: FinishReasonStop,
				}, nil
			default:
				t.Fatalf("unexpected call count: %d", callCount)
				return nil, nil
			}
		},
	}

	agent := NewAgent(model, WithTools(tool))
	result, err := agent.Generate(context.Background(), AgentCall{Prompt: "test"})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Steps, 2)

	// Response should carry text from step 1 even though step 2 is empty.
	require.Equal(t, "Let me check that.", result.Response.Content.Text())
}

func TestStopConditions(t *testing.T) {
	t.Parallel()

	// Create test steps
	step1 := StepResult{
		Response: Response{
			Content: ResponseContent{
				TextContent{Text: "Hello"},
			},
			FinishReason: FinishReasonToolCalls,
			Usage:        Usage{TotalTokens: 10},
		},
	}

	step2 := StepResult{
		Response: Response{
			Content: ResponseContent{
				TextContent{Text: "World"},
				ToolCallContent{ToolCallID: "call1", ToolName: "search", Input: `{"query": "test"}`},
			},
			FinishReason: FinishReasonStop,
			Usage:        Usage{TotalTokens: 15},
		},
	}

	step3 := StepResult{
		Response: Response{
			Content: ResponseContent{
				ReasoningContent{Text: "Let me think..."},
				FileContent{Data: []byte("data"), MediaType: "text/plain"},
			},
			FinishReason: FinishReasonLength,
			Usage:        Usage{TotalTokens: 20},
		},
	}

	t.Run("StepCountIs", func(t *testing.T) {
		t.Parallel()
		condition := StepCountIs(2)

		// Should not stop with 1 step
		require.False(t, condition([]StepResult{step1}))

		// Should stop with 2 steps
		require.True(t, condition([]StepResult{step1, step2}))

		// Should stop with more than 2 steps
		require.True(t, condition([]StepResult{step1, step2, step3}))

		// Should not stop with empty steps
		require.False(t, condition([]StepResult{}))
	})

	t.Run("HasToolCall", func(t *testing.T) {
		t.Parallel()
		condition := HasToolCall("search")

		// Should not stop when tool not called
		require.False(t, condition([]StepResult{step1}))

		// Should stop when tool is called in last step
		require.True(t, condition([]StepResult{step1, step2}))

		// Should not stop when tool called in earlier step but not last
		require.False(t, condition([]StepResult{step1, step2, step3}))

		// Should not stop with empty steps
		require.False(t, condition([]StepResult{}))

		// Should not stop when different tool is called
		differentToolCondition := HasToolCall("different_tool")
		require.False(t, differentToolCondition([]StepResult{step1, step2}))
	})

	t.Run("HasContent", func(t *testing.T) {
		t.Parallel()
		reasoningCondition := HasContent(ContentTypeReasoning)
		fileCondition := HasContent(ContentTypeFile)

		// Should not stop when content type not present
		require.False(t, reasoningCondition([]StepResult{step1, step2}))

		// Should stop when content type is present in last step
		require.True(t, reasoningCondition([]StepResult{step1, step2, step3}))
		require.True(t, fileCondition([]StepResult{step1, step2, step3}))

		// Should not stop with empty steps
		require.False(t, reasoningCondition([]StepResult{}))
	})

	t.Run("FinishReasonIs", func(t *testing.T) {
		t.Parallel()
		stopCondition := FinishReasonIs(FinishReasonStop)
		lengthCondition := FinishReasonIs(FinishReasonLength)

		// Should not stop when finish reason doesn't match
		require.False(t, stopCondition([]StepResult{step1}))

		// Should stop when finish reason matches in last step
		require.True(t, stopCondition([]StepResult{step1, step2}))
		require.True(t, lengthCondition([]StepResult{step1, step2, step3}))

		// Should not stop with empty steps
		require.False(t, stopCondition([]StepResult{}))
	})

	t.Run("MaxTokensUsed", func(t *testing.T) {
		condition := MaxTokensUsed(30)

		// Should not stop when under limit
		require.False(t, condition([]StepResult{step1}))        // 10 tokens
		require.False(t, condition([]StepResult{step1, step2})) // 25 tokens

		// Should stop when at or over limit
		require.True(t, condition([]StepResult{step1, step2, step3})) // 45 tokens

		// Should not stop with empty steps
		require.False(t, condition([]StepResult{}))
	})
}

func TestStopConditions_Integration(t *testing.T) {
	t.Parallel()

	t.Run("StepCountIs integration", func(t *testing.T) {
		t.Parallel()
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Mock response"},
					},
					Usage: Usage{
						InputTokens:  3,
						OutputTokens: 10,
						TotalTokens:  13,
					},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		agent := NewAgent(model, WithStopConditions(StepCountIs(1)))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "test prompt",
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, result.Steps, 1) // Should stop after 1 step
	})

	t.Run("Multiple stop conditions", func(t *testing.T) {
		t.Parallel()
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Mock response"},
					},
					Usage: Usage{
						InputTokens:  3,
						OutputTokens: 10,
						TotalTokens:  13,
					},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		agent := NewAgent(model, WithStopConditions(
			StepCountIs(5),                   // Stop after 5 steps
			FinishReasonIs(FinishReasonStop), // Or stop on finish reason
		))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "test prompt",
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		// Should stop on first condition met (finish reason stop)
		require.Equal(t, FinishReasonStop, result.Response.FinishReason)
	})
}

func TestPrepareStep(t *testing.T) {
	t.Parallel()

	t.Run("System prompt modification", func(t *testing.T) {
		t.Parallel()
		var capturedSystemPrompt string
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				// Capture the system message to verify it was modified
				if len(call.Prompt) > 0 && call.Prompt[0].Role == MessageRoleSystem {
					if len(call.Prompt[0].Content) > 0 {
						if textPart, ok := AsContentType[TextPart](call.Prompt[0].Content[0]); ok {
							capturedSystemPrompt = textPart.Text
						}
					}
				}
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		prepareStepFunc := func(ctx context.Context, options PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
			newSystem := "Modified system prompt for step " + fmt.Sprintf("%d", options.StepNumber)
			return ctx, PrepareStepResult{
				Model:    options.Model,
				Messages: options.Messages,
				System:   &newSystem,
			}, nil
		}

		agent := NewAgent(model, WithSystemPrompt("Original system prompt"))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt:      "test prompt",
			PrepareStep: prepareStepFunc,
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, "Modified system prompt for step 0", capturedSystemPrompt)
	})

	t.Run("Tool choice modification", func(t *testing.T) {
		t.Parallel()
		var capturedToolChoice *ToolChoice
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				capturedToolChoice = call.ToolChoice
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		prepareStepFunc := func(ctx context.Context, options PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
			toolChoice := ToolChoiceNone
			return ctx, PrepareStepResult{
				Model:      options.Model,
				Messages:   options.Messages,
				ToolChoice: &toolChoice,
			}, nil
		}

		agent := NewAgent(model)

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt:      "test prompt",
			PrepareStep: prepareStepFunc,
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.NotNil(t, capturedToolChoice)
		require.Equal(t, ToolChoiceNone, *capturedToolChoice)
	})

	t.Run("Active tools modification", func(t *testing.T) {
		t.Parallel()
		var capturedToolNames []string
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				// Capture tool names to verify active tools were modified
				for _, tool := range call.Tools {
					capturedToolNames = append(capturedToolNames, tool.GetName())
				}
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		tool1 := &mockTool{name: "tool1", description: "Tool 1"}
		tool2 := &mockTool{name: "tool2", description: "Tool 2"}
		tool3 := &mockTool{name: "tool3", description: "Tool 3"}

		prepareStepFunc := func(ctx context.Context, options PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
			activeTools := []string{"tool2"} // Only tool2 should be active
			return ctx, PrepareStepResult{
				Model:       options.Model,
				Messages:    options.Messages,
				ActiveTools: activeTools,
			}, nil
		}

		agent := NewAgent(model, WithTools(tool1, tool2, tool3))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt:      "test prompt",
			PrepareStep: prepareStepFunc,
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, capturedToolNames, 1)
		require.Equal(t, "tool2", capturedToolNames[0])
	})

	t.Run("No tools when DisableAllTools is true", func(t *testing.T) {
		t.Parallel()
		var capturedToolCount int
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				capturedToolCount = len(call.Tools)
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		tool1 := &mockTool{name: "tool1", description: "Tool 1"}

		prepareStepFunc := func(ctx context.Context, options PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
			return ctx, PrepareStepResult{
				Model:           options.Model,
				Messages:        options.Messages,
				DisableAllTools: true, // Disable all tools for this step
			}, nil
		}

		agent := NewAgent(model, WithTools(tool1))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt:      "test prompt",
			PrepareStep: prepareStepFunc,
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, 0, capturedToolCount) // No tools should be passed
	})

	t.Run("All fields modified together", func(t *testing.T) {
		t.Parallel()
		var capturedSystemPrompt string
		var capturedToolChoice *ToolChoice
		var capturedToolNames []string

		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				// Capture system prompt
				if len(call.Prompt) > 0 && call.Prompt[0].Role == MessageRoleSystem {
					if len(call.Prompt[0].Content) > 0 {
						if textPart, ok := AsContentType[TextPart](call.Prompt[0].Content[0]); ok {
							capturedSystemPrompt = textPart.Text
						}
					}
				}
				// Capture tool choice
				capturedToolChoice = call.ToolChoice
				// Capture tool names
				for _, tool := range call.Tools {
					capturedToolNames = append(capturedToolNames, tool.GetName())
				}
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		tool1 := &mockTool{name: "tool1", description: "Tool 1"}
		tool2 := &mockTool{name: "tool2", description: "Tool 2"}

		prepareStepFunc := func(ctx context.Context, options PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
			newSystem := "Step-specific system"
			toolChoice := SpecificToolChoice("tool1")
			activeTools := []string{"tool1"}
			return ctx, PrepareStepResult{
				Model:       options.Model,
				Messages:    options.Messages,
				System:      &newSystem,
				ToolChoice:  &toolChoice,
				ActiveTools: activeTools,
			}, nil
		}

		agent := NewAgent(model, WithSystemPrompt("Original system"), WithTools(tool1, tool2))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt:      "test prompt",
			PrepareStep: prepareStepFunc,
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, "Step-specific system", capturedSystemPrompt)
		require.NotNil(t, capturedToolChoice)
		require.Equal(t, SpecificToolChoice("tool1"), *capturedToolChoice)
		require.Len(t, capturedToolNames, 1)
		require.Equal(t, "tool1", capturedToolNames[0])
	})

	t.Run("Nil fields use parent values", func(t *testing.T) {
		t.Parallel()
		var capturedSystemPrompt string
		var capturedToolChoice *ToolChoice
		var capturedToolNames []string

		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				// Capture system prompt
				if len(call.Prompt) > 0 && call.Prompt[0].Role == MessageRoleSystem {
					if len(call.Prompt[0].Content) > 0 {
						if textPart, ok := AsContentType[TextPart](call.Prompt[0].Content[0]); ok {
							capturedSystemPrompt = textPart.Text
						}
					}
				}
				// Capture tool choice
				capturedToolChoice = call.ToolChoice
				// Capture tool names
				for _, tool := range call.Tools {
					capturedToolNames = append(capturedToolNames, tool.GetName())
				}
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		tool1 := &mockTool{name: "tool1", description: "Tool 1"}

		prepareStepFunc := func(ctx context.Context, options PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
			// All optional fields are nil, should use parent values
			return ctx, PrepareStepResult{
				Model:       options.Model,
				Messages:    options.Messages,
				System:      nil, // Use parent
				ToolChoice:  nil, // Use parent (auto)
				ActiveTools: nil, // Use parent (all tools)
			}, nil
		}

		agent := NewAgent(model, WithSystemPrompt("Parent system"), WithTools(tool1))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt:      "test prompt",
			PrepareStep: prepareStepFunc,
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, "Parent system", capturedSystemPrompt)
		require.NotNil(t, capturedToolChoice)
		require.Equal(t, ToolChoiceAuto, *capturedToolChoice) // Default
		require.Len(t, capturedToolNames, 1)
		require.Equal(t, "tool1", capturedToolNames[0])
	})

	t.Run("Empty ActiveTools means all tools", func(t *testing.T) {
		t.Parallel()
		var capturedToolNames []string
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				// Capture tool names to verify all tools are included
				for _, tool := range call.Tools {
					capturedToolNames = append(capturedToolNames, tool.GetName())
				}
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		tool1 := &mockTool{name: "tool1", description: "Tool 1"}
		tool2 := &mockTool{name: "tool2", description: "Tool 2"}

		prepareStepFunc := func(ctx context.Context, options PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
			return ctx, PrepareStepResult{
				Model:       options.Model,
				Messages:    options.Messages,
				ActiveTools: []string{}, // Empty slice means all tools
			}, nil
		}

		agent := NewAgent(model, WithTools(tool1, tool2))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt:      "test prompt",
			PrepareStep: prepareStepFunc,
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, capturedToolNames, 2) // All tools should be included
		require.Contains(t, capturedToolNames, "tool1")
		require.Contains(t, capturedToolNames, "tool2")
	})
}

func TestToolCallRepair(t *testing.T) {
	t.Parallel()

	t.Run("Valid tool call passes validation", func(t *testing.T) {
		t.Parallel()
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
						ToolCallContent{
							ToolCallID: "call1",
							ToolName:   "test_tool",
							Input:      `{"value": "test"}`, // Valid JSON with required field
						},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop, // Changed to stop to avoid infinite loop
				}, nil
			},
		}

		tool := &mockTool{
			name:        "test_tool",
			description: "Test tool",
			parameters: map[string]any{
				"value": map[string]any{"type": "string"},
			},
			required: []string{"value"},
			executeFunc: func(ctx context.Context, call ToolCall) (ToolResponse, error) {
				return ToolResponse{Content: "success", IsError: false}, nil
			},
		}

		agent := NewAgent(model, WithTools(tool), WithStopConditions(StepCountIs(2))) // Limit steps

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "test prompt",
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, result.Steps, 1) // Only one step since FinishReason is stop

		// Check that tool call was executed successfully
		toolCalls := result.Steps[0].Content.ToolCalls()
		require.Len(t, toolCalls, 1)
		require.False(t, toolCalls[0].Invalid) // Should be valid
	})

	t.Run("Invalid tool call without repair function", func(t *testing.T) {
		t.Parallel()
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
						ToolCallContent{
							ToolCallID: "call1",
							ToolName:   "test_tool",
							Input:      `{"wrong_field": "test"}`, // Missing required field
						},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop, // Changed to stop to avoid infinite loop
				}, nil
			},
		}

		tool := &mockTool{
			name:        "test_tool",
			description: "Test tool",
			parameters: map[string]any{
				"value": map[string]any{"type": "string"},
			},
			required: []string{"value"},
		}

		agent := NewAgent(model, WithTools(tool), WithStopConditions(StepCountIs(2))) // Limit steps

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "test prompt",
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, result.Steps, 1) // Only one step

		// Check that tool call was marked as invalid
		toolCalls := result.Steps[0].Content.ToolCalls()
		require.Len(t, toolCalls, 1)
		require.True(t, toolCalls[0].Invalid) // Should be invalid
		require.Contains(t, toolCalls[0].ValidationError.Error(), "missing required parameter: value")
	})

	t.Run("Invalid tool call with successful repair", func(t *testing.T) {
		t.Parallel()
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
						ToolCallContent{
							ToolCallID: "call1",
							ToolName:   "test_tool",
							Input:      `{"wrong_field": "test"}`, // Missing required field
						},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop, // Changed to stop
				}, nil
			},
		}

		tool := &mockTool{
			name:        "test_tool",
			description: "Test tool",
			parameters: map[string]any{
				"value": map[string]any{"type": "string"},
			},
			required: []string{"value"},
			executeFunc: func(ctx context.Context, call ToolCall) (ToolResponse, error) {
				return ToolResponse{Content: "repaired_success", IsError: false}, nil
			},
		}

		repairFunc := func(ctx context.Context, options ToolCallRepairOptions) (*ToolCallContent, error) {
			// Simple repair: add the missing required field
			repairedToolCall := options.OriginalToolCall
			repairedToolCall.Input = `{"value": "repaired"}`
			return &repairedToolCall, nil
		}

		agent := NewAgent(model, WithTools(tool), WithRepairToolCall(repairFunc), WithStopConditions(StepCountIs(2)))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "test prompt",
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, result.Steps, 1) // Only one step

		// Check that tool call was repaired and is now valid
		toolCalls := result.Steps[0].Content.ToolCalls()
		require.Len(t, toolCalls, 1)
		require.False(t, toolCalls[0].Invalid)                        // Should be valid after repair
		require.Equal(t, `{"value": "repaired"}`, toolCalls[0].Input) // Should have repaired input
	})

	t.Run("Invalid tool call with failed repair", func(t *testing.T) {
		t.Parallel()
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
						ToolCallContent{
							ToolCallID: "call1",
							ToolName:   "test_tool",
							Input:      `{"wrong_field": "test"}`, // Missing required field
						},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop, // Changed to stop
				}, nil
			},
		}

		tool := &mockTool{
			name:        "test_tool",
			description: "Test tool",
			parameters: map[string]any{
				"value": map[string]any{"type": "string"},
			},
			required: []string{"value"},
		}

		repairFunc := func(ctx context.Context, options ToolCallRepairOptions) (*ToolCallContent, error) {
			// Repair function fails
			return nil, errors.New("repair failed")
		}

		agent := NewAgent(model, WithTools(tool), WithRepairToolCall(repairFunc), WithStopConditions(StepCountIs(2)))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "test prompt",
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, result.Steps, 1) // Only one step

		// Check that tool call was marked as invalid since repair failed
		toolCalls := result.Steps[0].Content.ToolCalls()
		require.Len(t, toolCalls, 1)
		require.True(t, toolCalls[0].Invalid) // Should be invalid
		require.Contains(t, toolCalls[0].ValidationError.Error(), "missing required parameter: value")
	})

	t.Run("Nonexistent tool call", func(t *testing.T) {
		t.Parallel()
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
						ToolCallContent{
							ToolCallID: "call1",
							ToolName:   "nonexistent_tool",
							Input:      `{"value": "test"}`,
						},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop, // Changed to stop
				}, nil
			},
		}

		tool := &mockTool{name: "test_tool", description: "Test tool"}

		agent := NewAgent(model, WithTools(tool), WithStopConditions(StepCountIs(2)))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "test prompt",
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, result.Steps, 1) // Only one step

		// Check that tool call was marked as invalid due to nonexistent tool
		toolCalls := result.Steps[0].Content.ToolCalls()
		require.Len(t, toolCalls, 1)
		require.True(t, toolCalls[0].Invalid) // Should be invalid
		require.Contains(t, toolCalls[0].ValidationError.Error(), "tool not found: nonexistent_tool")
	})

	t.Run("Invalid JSON in tool call", func(t *testing.T) {
		t.Parallel()
		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				return &Response{
					Content: ResponseContent{
						TextContent{Text: "Response"},
						ToolCallContent{
							ToolCallID: "call1",
							ToolName:   "test_tool",
							Input:      `{invalid json}`, // Invalid JSON
						},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop, // Changed to stop
				}, nil
			},
		}

		tool := &mockTool{
			name:        "test_tool",
			description: "Test tool",
			parameters: map[string]any{
				"value": map[string]any{"type": "string"},
			},
			required: []string{"value"},
		}

		agent := NewAgent(model, WithTools(tool), WithStopConditions(StepCountIs(2)))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "test prompt",
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, result.Steps, 1) // Only one step

		// Check that tool call was marked as invalid due to invalid JSON
		toolCalls := result.Steps[0].Content.ToolCalls()
		require.Len(t, toolCalls, 1)
		require.True(t, toolCalls[0].Invalid) // Should be invalid
		require.Contains(t, toolCalls[0].ValidationError.Error(), "invalid JSON input")
	})
}

// Test media and image tool responses
func TestAgent_MediaToolResponses(t *testing.T) {
	t.Parallel()

	imageData := []byte{0x89, 0x50, 0x4E, 0x47} // PNG header bytes
	audioData := []byte{0x52, 0x49, 0x46, 0x46} // RIFF header bytes

	t.Run("Image tool response", func(t *testing.T) {
		t.Parallel()

		imageTool := &mockTool{
			name:        "generate_image",
			description: "Generates an image",
			executeFunc: func(ctx context.Context, call ToolCall) (ToolResponse, error) {
				return NewImageResponse(imageData, "image/png"), nil
			},
		}

		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				if len(call.Prompt) == 1 {
					// First call - request image tool
					return &Response{
						Content: []Content{
							ToolCallContent{
								ToolCallID: "img-1",
								ToolName:   "generate_image",
								Input:      `{}`,
							},
						},
						Usage:        Usage{TotalTokens: 10},
						FinishReason: FinishReasonToolCalls,
					}, nil
				}
				// Second call - after tool execution
				return &Response{
					Content:      []Content{TextContent{Text: "Image generated"}},
					Usage:        Usage{TotalTokens: 20},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		agent := NewAgent(model, WithTools(imageTool), WithStopConditions(StepCountIs(3)))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "Generate an image",
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, result.Steps, 2) // Tool call step + final response

		// Check tool results in first step
		toolResults := result.Steps[0].Content.ToolResults()
		require.Len(t, toolResults, 1)

		mediaResult, ok := toolResults[0].Result.(ToolResultOutputContentMedia)
		require.True(t, ok, "Expected media result")
		require.Equal(t, base64.StdEncoding.EncodeToString(imageData), mediaResult.Data)
		require.Equal(t, "image/png", mediaResult.MediaType)
	})

	t.Run("Media tool response (audio)", func(t *testing.T) {
		t.Parallel()

		audioTool := &mockTool{
			name:        "generate_audio",
			description: "Generates audio",
			executeFunc: func(ctx context.Context, call ToolCall) (ToolResponse, error) {
				return NewMediaResponse(audioData, "audio/wav"), nil
			},
		}

		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				if len(call.Prompt) == 1 {
					return &Response{
						Content: []Content{
							ToolCallContent{
								ToolCallID: "audio-1",
								ToolName:   "generate_audio",
								Input:      `{}`,
							},
						},
						Usage:        Usage{TotalTokens: 10},
						FinishReason: FinishReasonToolCalls,
					}, nil
				}
				return &Response{
					Content:      []Content{TextContent{Text: "Audio generated"}},
					Usage:        Usage{TotalTokens: 20},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		agent := NewAgent(model, WithTools(audioTool), WithStopConditions(StepCountIs(3)))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "Generate audio",
		})

		require.NoError(t, err)
		require.NotNil(t, result)

		toolResults := result.Steps[0].Content.ToolResults()
		require.Len(t, toolResults, 1)

		mediaResult, ok := toolResults[0].Result.(ToolResultOutputContentMedia)
		require.True(t, ok, "Expected media result")
		require.Equal(t, base64.StdEncoding.EncodeToString(audioData), mediaResult.Data)
		require.Equal(t, "audio/wav", mediaResult.MediaType)
	})

	t.Run("Media response with text", func(t *testing.T) {
		t.Parallel()

		imageTool := &mockTool{
			name:        "screenshot",
			description: "Takes a screenshot",
			executeFunc: func(ctx context.Context, call ToolCall) (ToolResponse, error) {
				resp := NewImageResponse(imageData, "image/png")
				resp.Content = "Screenshot captured successfully"
				return resp, nil
			},
		}

		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				if len(call.Prompt) == 1 {
					return &Response{
						Content: []Content{
							ToolCallContent{
								ToolCallID: "screen-1",
								ToolName:   "screenshot",
								Input:      `{}`,
							},
						},
						Usage:        Usage{TotalTokens: 10},
						FinishReason: FinishReasonToolCalls,
					}, nil
				}
				return &Response{
					Content:      []Content{TextContent{Text: "Done"}},
					Usage:        Usage{TotalTokens: 20},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		agent := NewAgent(model, WithTools(imageTool), WithStopConditions(StepCountIs(3)))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "Take a screenshot",
		})

		require.NoError(t, err)
		require.NotNil(t, result)

		toolResults := result.Steps[0].Content.ToolResults()
		require.Len(t, toolResults, 1)

		mediaResult, ok := toolResults[0].Result.(ToolResultOutputContentMedia)
		require.True(t, ok, "Expected media result")
		require.Equal(t, base64.StdEncoding.EncodeToString(imageData), mediaResult.Data)
		require.Equal(t, "image/png", mediaResult.MediaType)
		require.Equal(t, "Screenshot captured successfully", mediaResult.Text)
	})

	t.Run("Media response preserves metadata", func(t *testing.T) {
		t.Parallel()

		type ImageMetadata struct {
			Width  int `json:"width"`
			Height int `json:"height"`
		}

		imageTool := &mockTool{
			name:        "generate_image",
			description: "Generates an image",
			executeFunc: func(ctx context.Context, call ToolCall) (ToolResponse, error) {
				resp := NewImageResponse(imageData, "image/png")
				return WithResponseMetadata(resp, ImageMetadata{Width: 800, Height: 600}), nil
			},
		}

		model := &mockLanguageModel{
			generateFunc: func(ctx context.Context, call Call) (*Response, error) {
				if len(call.Prompt) == 1 {
					return &Response{
						Content: []Content{
							ToolCallContent{
								ToolCallID: "img-1",
								ToolName:   "generate_image",
								Input:      `{}`,
							},
						},
						Usage:        Usage{TotalTokens: 10},
						FinishReason: FinishReasonToolCalls,
					}, nil
				}
				return &Response{
					Content:      []Content{TextContent{Text: "Done"}},
					Usage:        Usage{TotalTokens: 20},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		agent := NewAgent(model, WithTools(imageTool), WithStopConditions(StepCountIs(3)))

		result, err := agent.Generate(context.Background(), AgentCall{
			Prompt: "Generate image",
		})

		require.NoError(t, err)
		require.NotNil(t, result)

		toolResults := result.Steps[0].Content.ToolResults()
		require.Len(t, toolResults, 1)

		// Check metadata was preserved
		require.NotEmpty(t, toolResults[0].ClientMetadata)

		var metadata ImageMetadata
		err = json.Unmarshal([]byte(toolResults[0].ClientMetadata), &metadata)
		require.NoError(t, err)
		require.Equal(t, 800, metadata.Width)
		require.Equal(t, 600, metadata.Height)
	})
}

func TestToResponseMessages_ProviderExecutedRouting(t *testing.T) {
	t.Parallel()

	// Build step content that mixes a provider-executed tool call/result
	// (e.g. web search) with a regular local tool call/result.
	content := []Content{
		// Provider-executed tool call.
		&ToolCallContent{
			ToolCallID:       "srvtoolu_01",
			ToolName:         "web_search",
			Input:            `{"query":"test"}`,
			ProviderExecuted: true,
		},
		// Provider-executed tool result.
		&ToolResultContent{
			ToolCallID:       "srvtoolu_01",
			ProviderExecuted: true,
		},
		// Regular (locally-executed) tool call.
		&ToolCallContent{
			ToolCallID: "toolu_02",
			ToolName:   "calculator",
			Input:      `{"expr":"1+1"}`,
		},
		// Regular tool result.
		&ToolResultContent{
			ToolCallID:     "toolu_02",
			Result:         ToolResultOutputContentText{Text: "2"},
			ClientMetadata: `{"precision":"high"}`,
		},
		// Some trailing text.
		&TextContent{Text: "Done."},
	}

	msgs := toResponseMessages(content)

	// Expect two messages: assistant + tool.
	require.Len(t, msgs, 2)

	// Assistant message should contain:
	//   1. provider-executed ToolCallPart
	//   2. provider-executed ToolResultPart
	//   3. regular ToolCallPart
	//   4. TextPart
	assistant := msgs[0]
	require.Equal(t, MessageRoleAssistant, assistant.Role)
	require.Len(t, assistant.Content, 4)

	// Verify provider-executed tool call is in assistant.
	tc1, ok := AsMessagePart[ToolCallPart](assistant.Content[0])
	require.True(t, ok)
	require.Equal(t, "srvtoolu_01", tc1.ToolCallID)
	require.True(t, tc1.ProviderExecuted)

	// Verify provider-executed tool result is in assistant.
	tr1, ok := AsMessagePart[ToolResultPart](assistant.Content[1])
	require.True(t, ok)
	require.Equal(t, "srvtoolu_01", tr1.ToolCallID)
	require.True(t, tr1.ProviderExecuted)

	// Verify regular tool call is in assistant.
	tc2, ok := AsMessagePart[ToolCallPart](assistant.Content[2])
	require.True(t, ok)
	require.Equal(t, "toolu_02", tc2.ToolCallID)
	require.False(t, tc2.ProviderExecuted)

	// Verify text part is in assistant.
	text, ok := AsMessagePart[TextPart](assistant.Content[3])
	require.True(t, ok)
	require.Equal(t, "Done.", text.Text)

	// Tool message should contain only the regular tool result.
	toolMsg := msgs[1]
	require.Equal(t, MessageRoleTool, toolMsg.Role)
	require.Len(t, toolMsg.Content, 1)

	// Verify regular tool result is in tool message and client metadata survived.
	tr2, ok := AsMessagePart[ToolResultPart](toolMsg.Content[0])
	require.True(t, ok)
	require.Equal(t, "toolu_02", tr2.ToolCallID)
	require.Equal(t, `{"precision":"high"}`, tr2.ClientMetadata)
	require.False(t, tr2.ProviderExecuted)
}

// TestAgent_Generate_ExecutableProviderTool verifies that an
// ExecutableProviderTool registered via WithProviderDefinedTools is
// executed by the agent when the model returns a matching tool call.
func TestAgent_Generate_ExecutableProviderTool(t *testing.T) {
	t.Parallel()

	runCalled := false
	execTool := NewExecutableProviderTool(
		ProviderDefinedTool{
			ID:   "test.computer",
			Name: "computer",
			Args: map[string]any{"display_width_px": 1920},
		},
		func(ctx context.Context, call ToolCall) (ToolResponse, error) {
			runCalled = true
			return NewTextResponse("screenshot taken"), nil
		},
	)

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			return &Response{
				Content: []Content{
					ToolCallContent{
						ToolCallID: "call-1",
						ToolName:   "computer",
						Input:      `{"action":"screenshot"}`,
					},
				},
				Usage:        Usage{TotalTokens: 10},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithProviderDefinedTools(execTool))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "take a screenshot",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, runCalled, "expected Run func to be called")
	require.Len(t, result.Steps, 1)

	// Verify tool result is in the response.
	var toolResults []ToolResultContent
	for _, c := range result.Response.Content {
		if tr, ok := AsContentType[ToolResultContent](c); ok {
			toolResults = append(toolResults, tr)
		}
	}
	require.Len(t, toolResults, 1)
	require.Equal(t, "call-1", toolResults[0].ToolCallID)
	require.Equal(t, "computer", toolResults[0].ToolName)

	textResult, ok := toolResults[0].Result.(ToolResultOutputContentText)
	require.True(t, ok)
	require.Equal(t, "screenshot taken", textResult.Text)
}

// TestAgent_Generate_ExecutableProviderTool_ActiveTools verifies that
// active tool filtering works for ExecutableProviderTool.
func TestAgent_Generate_ExecutableProviderTool_ActiveTools(t *testing.T) {
	t.Parallel()

	execTool := NewExecutableProviderTool(
		ProviderDefinedTool{
			ID:   "test.computer",
			Name: "computer",
			Args: map[string]any{"display_width_px": 1920},
		},
		func(ctx context.Context, call ToolCall) (ToolResponse, error) {
			return NewTextResponse("ok"), nil
		},
	)

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			// With ActiveTools=["other"], computer should be filtered out.
			require.Empty(t, call.Tools)

			return &Response{
				Content:      []Content{TextContent{Text: "no tools"}},
				Usage:        Usage{TotalTokens: 5},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithProviderDefinedTools(execTool))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt:      "test",
		ActiveTools: []string{"other"},
	})

	require.NoError(t, err)
	require.NotNil(t, result)
}

// TestAgent_Generate_ExecutableProviderTool_ActiveTools_Rejected
// verifies that a hallucinated tool call for an EPT excluded by
// activeTools is rejected at validation and execution time.
func TestAgent_Generate_ExecutableProviderTool_ActiveTools_Rejected(t *testing.T) {
	t.Parallel()

	runCalled := false
	execTool := NewExecutableProviderTool(
		ProviderDefinedTool{
			ID:   "test.computer",
			Name: "computer",
			Args: map[string]any{"display_width_px": 1920},
		},
		func(ctx context.Context, call ToolCall) (ToolResponse, error) {
			runCalled = true
			return NewTextResponse("ok"), nil
		},
	)

	callCount := 0
	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			callCount++
			if callCount == 1 {
				// Model hallucinates a call to the excluded tool.
				return &Response{
					Content: []Content{ToolCallContent{
						ToolCallID: "call-1",
						ToolName:   "computer",
						Input:      `{"action":"screenshot"}`,
					}},
					Usage:        Usage{TotalTokens: 5},
					FinishReason: FinishReasonToolCalls,
				}, nil
			}
			// Second call: model stops.
			return &Response{
				Content:      []Content{TextContent{Text: "done"}},
				Usage:        Usage{TotalTokens: 3},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithProviderDefinedTools(execTool))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt:      "test",
		ActiveTools: []string{"other"},
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, runCalled, "excluded EPT should not have been executed")

	// The tool call should have been marked invalid.
	var foundInvalidToolResult bool
	for _, step := range result.Steps {
		for _, content := range step.Content {
			if tr, ok := AsContentType[ToolResultContent](content); ok {
				if errResult, ok := tr.Result.(ToolResultOutputContentError); ok {
					require.Contains(t, errResult.Error.Error(), "tool not found")
					foundInvalidToolResult = true
				}
			}
		}
	}
	require.True(t, foundInvalidToolResult, "expected an error result for the excluded tool call")
}

// TestAgent_Stream_ExecutableProviderTool verifies that an
// ExecutableProviderTool works through the Stream path.
func TestAgent_Stream_ExecutableProviderTool(t *testing.T) {
	t.Parallel()

	runCalled := false
	execTool := NewExecutableProviderTool(
		ProviderDefinedTool{
			ID:   "test.computer",
			Name: "computer",
			Args: map[string]any{"display_width_px": 1920},
		},
		func(ctx context.Context, call ToolCall) (ToolResponse, error) {
			runCalled = true
			return NewTextResponse("screenshot taken"), nil
		},
	)

	model := &mockLanguageModel{
		streamFunc: func(ctx context.Context, call Call) (StreamResponse, error) {
			// First call issues the tool call; after the tool result comes
			// back the model stops, so the agent loop terminates.
			for _, msg := range call.Prompt {
				if msg.Role == MessageRoleTool {
					return func(yield func(StreamPart) bool) {
						yield(StreamPart{Type: StreamPartTypeTextStart, ID: "t"})
						yield(StreamPart{Type: StreamPartTypeTextDelta, ID: "t", Delta: "done"})
						yield(StreamPart{Type: StreamPartTypeTextEnd, ID: "t"})
						yield(StreamPart{
							Type:         StreamPartTypeFinish,
							FinishReason: FinishReasonStop,
							Usage:        Usage{TotalTokens: 5},
						})
					}, nil
				}
			}
			return func(yield func(StreamPart) bool) {
				if !yield(StreamPart{
					Type:          StreamPartTypeToolCall,
					ID:            "call-1",
					ToolCallName:  "computer",
					ToolCallInput: `{"action":"screenshot"}`,
				}) {
					return
				}
				yield(StreamPart{
					Type:         StreamPartTypeFinish,
					FinishReason: FinishReasonToolCalls,
					Usage:        Usage{TotalTokens: 10},
				})
			}, nil
		},
	}

	agent := NewAgent(model, WithProviderDefinedTools(execTool))
	result, err := agent.Stream(context.Background(), AgentStreamCall{
		Prompt: "take a screenshot",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, runCalled, "expected Run func to be called")
	require.Len(t, result.Steps, 2)

	// Verify tool result is in the step content.
	var toolResults []ToolResultContent
	for _, c := range result.Steps[0].Content {
		if tr, ok := AsContentType[ToolResultContent](c); ok {
			toolResults = append(toolResults, tr)
		}
	}
	require.Len(t, toolResults, 1)
	require.Equal(t, "call-1", toolResults[0].ToolCallID)
}

// TestAgent_PrepareTools_ExecutableProviderTool verifies that
// prepareTools emits a ProviderDefinedTool (not a FunctionTool) when
// an ExecutableProviderTool is registered via WithProviderDefinedTools.
func TestAgent_PrepareTools_ExecutableProviderTool(t *testing.T) {
	t.Parallel()

	execTool := NewExecutableProviderTool(
		ProviderDefinedTool{
			ID:   "test.computer",
			Name: "computer",
			Args: map[string]any{"display_width_px": 1920},
		},
		func(ctx context.Context, call ToolCall) (ToolResponse, error) {
			return NewTextResponse("ok"), nil
		},
	)

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			// Verify the tool is emitted as a ProviderDefinedTool.
			require.Len(t, call.Tools, 1)
			pdt, ok := call.Tools[0].(ProviderDefinedTool)
			require.True(t, ok, "expected ProviderDefinedTool, got %T", call.Tools[0])
			require.Equal(t, "computer", pdt.Name)
			require.Equal(t, "test.computer", pdt.ID)

			return &Response{
				Content:      []Content{TextContent{Text: "done"}},
				Usage:        Usage{TotalTokens: 5},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithProviderDefinedTools(execTool))
	_, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test",
	})
	require.NoError(t, err)
}

// TestAgent_ValidateToolCall_ExecutableProviderTool verifies that
// schema validation is skipped for executable provider tools, but
// JSON parsing is still checked.
func TestAgent_ValidateToolCall_ExecutableProviderTool(t *testing.T) {
	t.Parallel()

	execTool := NewExecutableProviderTool(
		ProviderDefinedTool{
			ID:   "test.computer",
			Name: "computer",
		},
		func(ctx context.Context, call ToolCall) (ToolResponse, error) {
			return NewTextResponse("ok"), nil
		},
	)

	a := &agent{
		settings: agentSettings{
			executableProviderTools: []ExecutableProviderTool{execTool},
		},
	}

	// Valid JSON should pass even without required fields.
	err := a.validateToolCall(ToolCallContent{
		ToolName: "computer",
		Input:    `{"action":"screenshot"}`,
	}, []AgentTool{}, []ExecutableProviderTool{execTool})
	require.NoError(t, err)

	// Invalid JSON should still fail.
	err = a.validateToolCall(ToolCallContent{
		ToolName: "computer",
		Input:    `not-json`,
	}, []AgentTool{}, []ExecutableProviderTool{execTool})
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid JSON")
}

// TestAgent_WithProviderDefinedTools_BackwardCompat verifies that
// passing a plain ProviderDefinedTool to WithProviderDefinedTools
// still works (web search path).
func TestAgent_WithProviderDefinedTools_BackwardCompat(t *testing.T) {
	t.Parallel()

	webSearch := ProviderDefinedTool{
		ID:   "anthropic.web_search",
		Name: "web_search",
		Args: map[string]any{"max_results": 5},
	}

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			require.Len(t, call.Tools, 1)
			pdt, ok := call.Tools[0].(ProviderDefinedTool)
			require.True(t, ok, "expected ProviderDefinedTool, got %T", call.Tools[0])
			require.Equal(t, "web_search", pdt.Name)
			require.Equal(t, "anthropic.web_search", pdt.ID)

			return &Response{
				Content:      []Content{TextContent{Text: "search results"}},
				Usage:        Usage{TotalTokens: 5},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithProviderDefinedTools(webSearch))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "search for something",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "search results", result.Response.Content.Text())
}

// TestAgent_Generate_ExecutableProviderTool_ImageBase64 verifies that
// image data returned by an ExecutableProviderTool's run function is
// base64-encoded when stored in ToolResultOutputContentMedia.Data.
func TestAgent_Generate_ExecutableProviderTool_ImageBase64(t *testing.T) {
	t.Parallel()

	rawPNG := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

	execTool := NewExecutableProviderTool(
		ProviderDefinedTool{
			ID:   "test.computer",
			Name: "computer",
			Args: map[string]any{"display_width_px": 1920},
		},
		func(ctx context.Context, call ToolCall) (ToolResponse, error) {
			return NewImageResponse(rawPNG, "image/png"), nil
		},
	)

	callCount := 0
	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			callCount++
			if callCount == 1 {
				return &Response{
					Content: []Content{
						ToolCallContent{
							ToolCallID: "call-1",
							ToolName:   "computer",
							Input:      `{"action":"screenshot"}`,
						},
					},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonToolCalls,
				}, nil
			}
			return &Response{
				Content:      []Content{TextContent{Text: "done"}},
				Usage:        Usage{TotalTokens: 5},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithProviderDefinedTools(execTool))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "take a screenshot",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Steps, 2)

	// The tool result in the first step must have base64-encoded data.
	toolResults := result.Steps[0].Content.ToolResults()
	require.Len(t, toolResults, 1)

	mediaResult, ok := toolResults[0].Result.(ToolResultOutputContentMedia)
	require.True(t, ok, "expected media result")
	require.Equal(t, base64.StdEncoding.EncodeToString(rawPNG), mediaResult.Data)
	require.Equal(t, "image/png", mediaResult.MediaType)
}

// TestAgent_Generate_ExecutableProviderTool_Error verifies that a Go error
// returned from an ExecutableProviderTool's run function reaches the model
// as an error result, like any other tool failure.
func TestAgent_Generate_ExecutableProviderTool_Error(t *testing.T) {
	t.Parallel()

	execTool := NewExecutableProviderTool(
		ProviderDefinedTool{
			ID:   "test.computer",
			Name: "computer",
			Args: map[string]any{"display_width_px": 1920},
		},
		func(ctx context.Context, call ToolCall) (ToolResponse, error) {
			return ToolResponse{}, fmt.Errorf("vnc connection lost")
		},
	)

	callCount := 0
	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			callCount++
			if callCount > 1 {
				return &Response{
					Content:      []Content{TextContent{Text: "the screen is unavailable"}},
					Usage:        Usage{TotalTokens: 10},
					FinishReason: FinishReasonStop,
				}, nil
			}
			return &Response{
				Content: []Content{
					ToolCallContent{
						ToolCallID: "call-1",
						ToolName:   "computer",
						Input:      `{"action":"screenshot"}`,
					},
				},
				Usage:        Usage{TotalTokens: 10},
				FinishReason: FinishReasonToolCalls,
			}, nil
		},
	}

	agent := NewAgent(model, WithProviderDefinedTools(execTool), WithStopConditions(StepCountIs(5)))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "take a screenshot",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	// The tool failure is reported to the model, which gets to answer.
	require.Equal(t, 2, callCount)
	require.Len(t, result.Steps, 2)

	results := result.Steps[0].Content.ToolResults()
	require.Len(t, results, 1)
	errResult, ok := results[0].Result.(ToolResultOutputContentError)
	require.True(t, ok, "the tool failure must be recorded as an error result")
	require.EqualError(t, errResult.Error, "vnc connection lost")
}

// TestAgent_Generate_CancelDuringToolEndsRun pins that a cancel still ends a
// Generate run now that a tool's error no longer does.
func TestAgent_Generate_CancelDuringToolEndsRun(t *testing.T) {
	t.Parallel()

	type input struct{}
	ctx, cancel := context.WithCancel(context.Background())

	toolRuns := 0
	tool := NewAgentTool("boom", "cancels the run",
		func(ctx context.Context, in input, call ToolCall) (ToolResponse, error) {
			toolRuns++
			cancel()
			return ToolResponse{}, errors.New("could not finish")
		})

	callCount := 0
	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			callCount++
			return &Response{
				Content: []Content{
					ToolCallContent{ToolCallID: "call-1", ToolName: "boom", Input: `{}`},
				},
				Usage:        Usage{TotalTokens: 10},
				FinishReason: FinishReasonToolCalls,
			}, nil
		},
	}

	agent := NewAgent(model, WithTools(tool))
	_, err := agent.Generate(ctx, AgentCall{Prompt: "run boom"})

	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, callCount, "the model must not be asked again after a cancel")
	require.Equal(t, 1, toolRuns)
}

func TestAgent_Generate_StopTurn(t *testing.T) {
	t.Parallel()

	type TestInput struct {
		Value string `json:"value" description:"Test value"`
	}

	tool1 := NewAgentTool(
		"tool1",
		"Test tool",
		func(ctx context.Context, input TestInput, _ ToolCall) (ToolResponse, error) {
			resp := NewTextErrorResponse("permission denied: this tool call was blocked")
			resp.StopTurn = true
			return resp, nil
		},
	)

	callCount := 0
	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			callCount++
			return &Response{
				Content: []Content{
					ToolCallContent{
						ToolCallID: "call-1",
						ToolName:   "tool1",
						Input:      `{"value":"test"}`,
					},
				},
				Usage: Usage{
					InputTokens:  10,
					OutputTokens: 5,
					TotalTokens:  15,
				},
				FinishReason: FinishReasonToolCalls,
			}, nil
		},
	}

	agent := NewAgent(model, WithTools(tool1))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test-input",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	// The model should only be called once — StopTurn prevents the second call.
	require.Equal(t, 1, callCount)
	require.Len(t, result.Steps, 1)

	// The tool result should still be in the step content.
	toolResults := result.Steps[0].Content.ToolResults()
	require.Len(t, toolResults, 1)
	require.Equal(t, "tool1", toolResults[0].ToolName)
	require.True(t, toolResults[0].StopTurn)

	// The final response also includes the stop-marked tool result.
	responseResults := result.Response.Content.ToolResults()
	require.Len(t, responseResults, 1)
	require.True(t, responseResults[0].StopTurn)
}

func TestAgent_Generate_StopTurn_NotSet(t *testing.T) {
	t.Parallel()

	type TestInput struct {
		Value string `json:"value" description:"Test value"`
	}

	tool1 := NewAgentTool(
		"tool1",
		"Test tool",
		func(ctx context.Context, input TestInput, _ ToolCall) (ToolResponse, error) {
			return NewTextErrorResponse("normal error"), nil
		},
	)

	callCount := 0
	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			callCount++
			switch callCount {
			case 1:
				return &Response{
					Content: []Content{
						ToolCallContent{
							ToolCallID: "call-1",
							ToolName:   "tool1",
							Input:      `{"value":"test"}`,
						},
					},
					Usage: Usage{
						InputTokens:  10,
						OutputTokens: 5,
						TotalTokens:  15,
					},
					FinishReason: FinishReasonToolCalls,
				}, nil
			case 2:
				return &Response{
					Content: []Content{
						TextContent{Text: "Done"},
					},
					Usage:        Usage{InputTokens: 3, OutputTokens: 5, TotalTokens: 8},
					FinishReason: FinishReasonStop,
				}, nil
			default:
				t.Fatalf("Unexpected call count: %d", callCount)
				return nil, nil
			}
		},
	}

	agent := NewAgent(model, WithTools(tool1))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test-input",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	// Without StopTurn, the model gets a second call.
	require.Equal(t, 2, callCount)
	require.Len(t, result.Steps, 2)

	// StopTurn should be false on the tool result.
	toolResults := result.Steps[0].Content.ToolResults()
	require.Len(t, toolResults, 1)
	require.False(t, toolResults[0].StopTurn)
}

func TestAgent_Generate_ToolPanicBecomesFailedResult(t *testing.T) {
	t.Parallel()

	type PanicInput struct {
		Value string `json:"value" description:"Test value"`
	}

	panickingTool := NewAgentTool(
		"panicking_tool",
		"A tool that always panics",
		func(ctx context.Context, input PanicInput, _ ToolCall) (ToolResponse, error) {
			panic("nil pointer in tool implementation")
		},
	)

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			return &Response{
				Content: []Content{
					ToolCallContent{
						ToolCallID: "call-panic",
						ToolName:   "panicking_tool",
						Input:      `{"value":"boom"}`,
					},
				},
				Usage:        Usage{InputTokens: 3, OutputTokens: 10, TotalTokens: 13},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithTools(panickingTool))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test-input",
	})

	// The process must survive the panic and surface it as a failed tool
	// result instead.
	require.NoError(t, err)
	require.NotNil(t, result)

	var toolResults []ToolResultContent
	for _, content := range result.Response.Content {
		if toolResult, ok := AsContentType[ToolResultContent](content); ok {
			toolResults = append(toolResults, toolResult)
		}
	}
	require.Len(t, toolResults, 1)
	require.Equal(t, "call-panic", toolResults[0].ToolCallID)

	errResult, ok := toolResults[0].Result.(ToolResultOutputContentError)
	require.True(t, ok, "expected error result, got %T", toolResults[0].Result)
	require.ErrorContains(t, errResult.Error, "panicking_tool")
	require.ErrorContains(t, errResult.Error, "nil pointer in tool implementation")
}

func TestAgent_Generate_ParallelToolPanicBecomesFailedResult(t *testing.T) {
	t.Parallel()

	type PanicInput struct {
		Value string `json:"value" description:"Test value"`
	}

	panickingTool := NewParallelAgentTool(
		"panicking_parallel_tool",
		"A parallel tool that always panics",
		func(ctx context.Context, input PanicInput, _ ToolCall) (ToolResponse, error) {
			panic("parallel boom")
		},
	)

	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			return &Response{
				Content: []Content{
					ToolCallContent{
						ToolCallID: "call-parallel-panic",
						ToolName:   "panicking_parallel_tool",
						Input:      `{"value":"boom"}`,
					},
				},
				Usage:        Usage{InputTokens: 3, OutputTokens: 10, TotalTokens: 13},
				FinishReason: FinishReasonStop,
			}, nil
		},
	}

	agent := NewAgent(model, WithTools(panickingTool))
	result, err := agent.Generate(context.Background(), AgentCall{
		Prompt: "test-input",
	})

	require.NoError(t, err)
	require.NotNil(t, result)

	var toolResults []ToolResultContent
	for _, content := range result.Response.Content {
		if toolResult, ok := AsContentType[ToolResultContent](content); ok {
			toolResults = append(toolResults, toolResult)
		}
	}
	require.Len(t, toolResults, 1)

	errResult, ok := toolResults[0].Result.(ToolResultOutputContentError)
	require.True(t, ok, "expected error result, got %T", toolResults[0].Result)
	require.ErrorContains(t, errResult.Error, "panicking_parallel_tool")
	require.ErrorContains(t, errResult.Error, "parallel boom")
}

// TestAgent_SkipsToolDispatchOnAbnormalFinish_NonStreaming mirrors the
// stream-path guard on Generate: a response carrying tool calls but ending
// length, content-filter, or error must not execute them — the arguments
// may have been cut short (CHARM-2020).
func TestAgent_SkipsToolDispatchOnAbnormalFinish_NonStreaming(t *testing.T) {
	t.Parallel()

	for _, reason := range []FinishReason{FinishReasonLength, FinishReasonError, FinishReasonContentFilter, FinishReasonUnknown} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()

			var toolExecuted bool
			model := &mockLanguageModel{
				generateFunc: func(ctx context.Context, call Call) (*Response, error) {
					return &Response{
						Content: []Content{
							ToolCallContent{ToolCallID: "call-x", ToolName: "echo", Input: `{"message":"hi"}`},
						},
						FinishReason: reason,
						Usage:        Usage{TotalTokens: 10},
					}, nil
				},
			}

			echoTool := &trackingEchoTool{onExecute: func() { toolExecuted = true }}
			agent := NewAgent(model, WithTools(echoTool))

			result, err := agent.Generate(context.Background(), AgentCall{Prompt: "test"})
			require.NoError(t, err)
			require.False(t, toolExecuted, "tool must not be dispatched when finish_reason is %s", reason)
			require.Equal(t, reason, result.Response.FinishReason)
			require.Len(t, result.Steps, 1)
		})
	}
}

// TestAgent_StopWithToolCallsStillDispatches documents the tolerated shape:
// some providers report stop on a tool turn. Unlike abnormal finishes
// (length/error/content-filter/unknown), stop carries no truncation risk,
// so dispatch proceeds.
func TestAgent_StopWithToolCallsStillDispatches(t *testing.T) {
	t.Parallel()

	var toolExecuted bool
	model := &mockLanguageModel{
		generateFunc: func(ctx context.Context, call Call) (*Response, error) {
			for _, m := range call.Prompt {
				if m.Role == MessageRoleTool {
					return &Response{
						Content:      []Content{TextContent{Text: "done"}},
						FinishReason: FinishReasonStop,
						Usage:        Usage{TotalTokens: 5},
					}, nil
				}
			}
			return &Response{
				Content: []Content{
					ToolCallContent{ToolCallID: "call-x", ToolName: "echo", Input: `{"message":"hi"}`},
				},
				FinishReason: FinishReasonStop,
				Usage:        Usage{TotalTokens: 10},
			}, nil
		},
	}

	echoTool := &trackingEchoTool{onExecute: func() { toolExecuted = true }}
	agent := NewAgent(model, WithTools(echoTool))

	result, err := agent.Generate(context.Background(), AgentCall{Prompt: "test"})
	require.NoError(t, err)
	require.True(t, toolExecuted, "stop with tool calls must still dispatch")
	// The loop stops after one step because the finish reason is stop, not
	// tool_calls — but the tool result is recorded in the step content.
	require.Len(t, result.Steps, 1)
	var results []ToolResultContent
	for _, c := range result.Steps[0].Content {
		if tr, ok := AsContentType[ToolResultContent](c); ok {
			results = append(results, tr)
		}
	}
	require.Len(t, results, 1)
	require.Equal(t, "call-x", results[0].ToolCallID)
}

// TestAgent_NoRepairOnAbnormalFinish_NonStreaming guards CHARM-2020: when a
// response ends abnormally, the agent must not invoke the repair callback —
// which can be an extra model call — on arguments that may be truncated.
func TestAgent_NoRepairOnAbnormalFinish_NonStreaming(t *testing.T) {
	t.Parallel()

	for _, reason := range []FinishReason{FinishReasonLength, FinishReasonError, FinishReasonContentFilter, FinishReasonUnknown} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()

			var repaired bool
			model := &mockLanguageModel{
				generateFunc: func(ctx context.Context, call Call) (*Response, error) {
					return &Response{
						Content: []Content{
							ToolCallContent{ToolCallID: "call-x", ToolName: "echo", Input: `{"message":"tr`},
						},
						FinishReason: reason,
						Usage:        Usage{TotalTokens: 10},
					}, nil
				},
			}

			agent := NewAgent(
				model,
				WithTools(&trackingEchoTool{}),
				WithRepairToolCall(func(ctx context.Context, options ToolCallRepairOptions) (*ToolCallContent, error) {
					repaired = true
					repairedCall := options.OriginalToolCall
					repairedCall.Input = `{"message":"fixed"}`
					return &repairedCall, nil
				}),
			)

			result, err := agent.Generate(context.Background(), AgentCall{Prompt: "test"})
			require.NoError(t, err)
			require.False(t, repaired, "repair must not run when finish_reason is %s", reason)
			require.Len(t, result.Steps, 1)
		})
	}
}

func TestPrepareCall(t *testing.T) {
	t.Parallel()

	systemFromCall := func(call Call) string {
		if len(call.Prompt) == 0 || call.Prompt[0].Role != MessageRoleSystem {
			return ""
		}
		if len(call.Prompt[0].Content) == 0 {
			return ""
		}
		text, ok := AsContentType[TextPart](call.Prompt[0].Content[0])
		if !ok {
			return ""
		}
		return text.Text
	}

	t.Run("hook can override system prompt via CallOptions", func(t *testing.T) {
		t.Parallel()

		var captured string
		model := &mockLanguageModel{
			generateFunc: func(_ context.Context, call Call) (*Response, error) {
				captured = systemFromCall(call)
				return &Response{
					Content:      ResponseContent{TextContent{Text: "ok"}},
					Usage:        Usage{TotalTokens: 1},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		type promptRef struct{ Name string }
		hook := func(ctx context.Context, c *AgentCall) (context.Context, error) {
			ref, ok := c.CallOptions.(promptRef)
			require.True(t, ok)
			require.NotNil(t, c.SystemPrompt, "prepareCall should resolve SystemPrompt before the hook")
			require.Equal(t, "agent default", *c.SystemPrompt)
			s := "fetched: " + ref.Name
			c.SystemPrompt = &s
			return ctx, nil
		}

		agent := NewAgent(model, WithSystemPrompt("agent default"), WithPrepareCall(hook))

		_, err := agent.Generate(context.Background(), AgentCall{
			Prompt:      "user input",
			CallOptions: promptRef{Name: "support-bot"},
		})

		require.NoError(t, err)
		require.Equal(t, "fetched: support-bot", captured)
	})

	t.Run("explicit SystemPrompt without hook bypasses agent default", func(t *testing.T) {
		t.Parallel()

		var captured string
		model := &mockLanguageModel{
			generateFunc: func(_ context.Context, call Call) (*Response, error) {
				captured = systemFromCall(call)
				return &Response{
					Content:      ResponseContent{TextContent{Text: "ok"}},
					Usage:        Usage{TotalTokens: 1},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		agent := NewAgent(model, WithSystemPrompt("agent default"))

		override := "explicit per-call system"
		_, err := agent.Generate(context.Background(), AgentCall{
			SystemPrompt: &override,
			Prompt:       "user input",
		})

		require.NoError(t, err)
		require.Equal(t, "explicit per-call system", captured)
	})

	t.Run("PrepareStep can still override the prepared system", func(t *testing.T) {
		t.Parallel()

		var captured string
		model := &mockLanguageModel{
			generateFunc: func(_ context.Context, call Call) (*Response, error) {
				captured = systemFromCall(call)
				return &Response{
					Content:      ResponseContent{TextContent{Text: "ok"}},
					Usage:        Usage{TotalTokens: 1},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		hook := func(ctx context.Context, c *AgentCall) (context.Context, error) {
			s := "from prepare call"
			c.SystemPrompt = &s
			return ctx, nil
		}
		prepareStep := func(ctx context.Context, _ PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
			s := "from prepare step"
			return ctx, PrepareStepResult{System: &s}, nil
		}

		agent := NewAgent(model, WithSystemPrompt("agent default"), WithPrepareCall(hook))

		_, err := agent.Generate(context.Background(), AgentCall{
			Prompt:      "user input",
			PrepareStep: prepareStep,
		})

		require.NoError(t, err)
		require.Equal(t, "from prepare step", captured)
	})

	t.Run("hook clearing SystemPrompt falls back to agent default", func(t *testing.T) {
		t.Parallel()

		var captured string
		model := &mockLanguageModel{
			generateFunc: func(_ context.Context, call Call) (*Response, error) {
				captured = systemFromCall(call)
				return &Response{
					Content:      ResponseContent{TextContent{Text: "ok"}},
					Usage:        Usage{TotalTokens: 1},
					FinishReason: FinishReasonStop,
				}, nil
			},
		}

		hook := func(ctx context.Context, c *AgentCall) (context.Context, error) {
			c.SystemPrompt = nil
			return ctx, nil
		}

		agent := NewAgent(model, WithSystemPrompt("agent default"), WithPrepareCall(hook))

		_, err := agent.Generate(context.Background(), AgentCall{Prompt: "user input"})
		require.NoError(t, err)
		require.Equal(t, "agent default", captured)
	})

	t.Run("Stream forwards explicit SystemPrompt through AgentCall conversion", func(t *testing.T) {
		t.Parallel()

		var captured string
		model := &mockLanguageModel{
			streamFunc: func(_ context.Context, call Call) (StreamResponse, error) {
				captured = systemFromCall(call)
				return func(yield func(StreamPart) bool) {
					yield(StreamPart{
						Type:         StreamPartTypeFinish,
						Usage:        Usage{TotalTokens: 1},
						FinishReason: FinishReasonStop,
					})
				}, nil
			},
		}

		agent := NewAgent(model, WithSystemPrompt("agent default"))

		override := "explicit per-call system"
		_, err := agent.Stream(context.Background(), AgentStreamCall{
			SystemPrompt: &override,
			Prompt:       "user input",
		})
		require.NoError(t, err)
		require.Equal(t, "explicit per-call system", captured)
	})
}

func TestPrepareCallToolRepair(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"Generate", "Stream"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			var prompt []Message
			var repaired ToolCallRepairOptions
			model := &mockLanguageModel{
				generateFunc: func(_ context.Context, call Call) (*Response, error) {
					prompt = call.Prompt
					return &Response{
						Content:      ResponseContent{ToolCallContent{ToolCallID: "id", ToolName: "echo", Input: "{"}},
						FinishReason: FinishReasonToolCalls,
					}, nil
				},
				streamFunc: func(_ context.Context, call Call) (StreamResponse, error) {
					prompt = call.Prompt
					return func(yield func(StreamPart) bool) {
						if !yield(StreamPart{Type: StreamPartTypeToolCall, ID: "id", ToolCallName: "echo", ToolCallInput: "{"}) {
							return
						}
						yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonToolCalls})
					}, nil
				},
			}
			prepare := func(ctx context.Context, call *AgentCall) (context.Context, error) {
				system, ok := call.CallOptions.(string)
				require.True(t, ok)
				call.SystemPrompt = &system
				call.RepairToolCall = func(_ context.Context, options ToolCallRepairOptions) (*ToolCallContent, error) {
					repaired = options
					fixed := options.OriginalToolCall
					fixed.Input = `{"message":"fixed"}`
					return &fixed, nil
				}
				return ctx, nil
			}
			agent := NewAgent(model, WithTools(&EchoTool{}), WithStopConditions(StepCountIs(1)))
			var err error
			if mode == "Stream" {
				_, err = agent.Stream(t.Context(), AgentStreamCall{Prompt: "test", CallOptions: "dynamic", PrepareCall: prepare})
			} else {
				_, err = agent.Generate(t.Context(), AgentCall{Prompt: "test", CallOptions: "dynamic", PrepareCall: prepare})
			}
			require.NoError(t, err)
			require.Equal(t, "dynamic", repaired.SystemPrompt)
			require.Len(t, prompt, 2)
			require.Equal(t, prompt, repaired.Messages)
		})
	}
}
