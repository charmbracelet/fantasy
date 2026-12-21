package fantasy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrepareStepExplicitSystemReachesRepair(t *testing.T) {
	t.Parallel()
	const fallback = "agent default"
	for _, tc := range []struct {
		name     string
		override *string
		want     string
	}{
		{name: "override", override: new("step instructions"), want: "step instructions"},
		{name: "clear", override: new(""), want: ""},
		{name: "inherit", want: fallback},
	} {
		for _, mode := range []string{"generate", "stream"} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				const bad = `{}`
				var prompts []Prompt
				model := &mockLanguageModel{
					generateFunc: func(_ context.Context, call Call) (*Response, error) {
						prompts = append(prompts, call.Prompt)
						return &Response{
							Content:      ResponseContent{ToolCallContent{ToolCallID: "echo-1", ToolName: "echo", Input: bad}},
							FinishReason: FinishReasonToolCalls,
						}, nil
					},
					streamFunc: func(_ context.Context, call Call) (StreamResponse, error) {
						prompts = append(prompts, call.Prompt)
						return func(yield func(StreamPart) bool) {
							if yield(StreamPart{Type: StreamPartTypeToolCall, ID: "echo-1", ToolCallName: "echo", ToolCallInput: bad}) {
								yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonToolCalls})
							}
						}, nil
					},
				}
				var reported []string
				var repairedPrompts []Prompt
				repair := func(_ context.Context, opts ToolCallRepairOptions) (*ToolCallContent, error) {
					reported = append(reported, opts.SystemPrompt)
					repairedPrompts = append(repairedPrompts, opts.Messages)
					fixed := opts.OriginalToolCall
					fixed.Input = `{"value":"fixed"}`
					return &fixed, nil
				}
				var executed int
				tool := &mockTool{
					name:     "echo",
					required: []string{"value"},
					executeFunc: func(_ context.Context, _ ToolCall) (ToolResponse, error) {
						executed++
						return ToolResponse{Content: "ok"}, nil
					},
				}
				prepare := func(ctx context.Context, opts PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
					if opts.StepNumber == 0 {
						return ctx, PrepareStepResult{System: tc.override}, nil
					}
					return ctx, PrepareStepResult{}, nil
				}
				agent := NewAgent(model, WithSystemPrompt(fallback), WithTools(tool), WithRepairToolCall(repair), WithStopConditions(StepCountIs(2)))
				var err error
				if mode == "generate" {
					_, err = agent.Generate(t.Context(), AgentCall{Prompt: "echo", PrepareStep: prepare, RepairToolCall: repair})
				} else {
					_, err = agent.Stream(t.Context(), AgentStreamCall{Prompt: "echo", PrepareStep: prepare, RepairToolCall: repair})
				}
				require.NoError(t, err)
				require.Equal(t, 2, executed)
				require.Len(t, prompts, 2)
				if tc.want == "" {
					require.Equal(t, NewUserMessage("echo"), prompts[0][0])
				} else {
					require.Equal(t, NewSystemMessage(tc.want), prompts[0][0])
				}
				require.Equal(t, NewSystemMessage(fallback), prompts[1][0])
				require.Equal(t, prompts, repairedPrompts)
				require.Equal(t, []string{tc.want, fallback}, reported)
			})
		}
	}
}
