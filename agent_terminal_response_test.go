package fantasy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAgentGenerateKeepsTerminalStepWithoutTextOnAbnormalFinish(t *testing.T) {
	t.Parallel()

	for _, reason := range []FinishReason{
		FinishReasonLength, FinishReasonError, FinishReasonContentFilter,
		FinishReasonUnknown, FinishReasonOther, FinishReasonStop,
	} {
		t.Run(string(reason), func(t *testing.T) {
			calls := 0
			model := &mockLanguageModel{generateFunc: func(context.Context, Call) (*Response, error) {
				calls++
				if calls == 1 {
					return &Response{
						Content: ResponseContent{
							TextContent{Text: "Let me check."},
							ToolCallContent{ToolCallID: "call-1", ToolName: "echo", Input: "{}"},
						},
						FinishReason: FinishReasonToolCalls,
					}, nil
				}
				return &Response{FinishReason: reason, Usage: Usage{TotalTokens: 17}}, nil
			}}
			tool := NewAgentTool("echo", "Return a fixed value", func(context.Context, struct{}, ToolCall) (ToolResponse, error) {
				return ToolResponse{Content: "ok"}, nil
			})
			result, err := NewAgent(model, WithTools(tool)).Generate(t.Context(), AgentCall{Prompt: "test"})
			require.NoError(t, err)
			require.Equal(t, 2, calls)
			require.Len(t, result.Steps, 2)
			require.Equal(t, reason, result.Steps[1].FinishReason)
			if reason == FinishReasonStop {
				require.Equal(t, "Let me check.", result.Response.Content.Text())
				return
			}
			require.Equal(t, result.Steps[1].Response, result.Response)
			require.Equal(t, "Let me check.", result.Steps[0].Content.Text())
		})
	}
}
