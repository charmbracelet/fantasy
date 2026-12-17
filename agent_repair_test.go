package fantasy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAgent_RepairToolCallResolution verifies that Generate and Stream repair
// invalid tool calls with the resolved repair function (per-call over
// agent-level) and hand it the step's system prompt.
func TestAgent_RepairToolCallResolution(t *testing.T) {
	t.Parallel()

	const badInput = `{"wrong":"x"}`

	repairWith := func(input string, called *bool) RepairToolCallFunction {
		return func(_ context.Context, options ToolCallRepairOptions) (*ToolCallContent, error) {
			*called = true
			c := options.OriginalToolCall
			c.Input = input
			return &c, nil
		}
	}

	newModel := func() *mockLanguageModel {
		return &mockLanguageModel{
			generateFunc: func(context.Context, Call) (*Response, error) {
				return &Response{
					Content: ResponseContent{
						ToolCallContent{ToolCallID: "call1", ToolName: "echo", Input: badInput},
					},
					FinishReason: FinishReasonToolCalls,
				}, nil
			},
			streamFunc: func(context.Context, Call) (StreamResponse, error) {
				return func(yield func(StreamPart) bool) {
					if !yield(StreamPart{Type: StreamPartTypeToolCall, ID: "call1", ToolCallName: "echo", ToolCallInput: badInput}) {
						return
					}
					yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonToolCalls})
				}, nil
			},
		}
	}

	firstToolCall := func(t *testing.T, result *AgentResult) ToolCallContent {
		t.Helper()
		require.NotEmpty(t, result.Steps)
		calls := result.Steps[0].Content.ToolCalls()
		require.Len(t, calls, 1)
		return calls[0]
	}

	type runFunc func(ctx context.Context, a Agent, perCall RepairToolCallFunction, prepare PrepareStepFunction) (*AgentResult, error)
	runs := map[string]runFunc{
		"Generate": func(ctx context.Context, a Agent, perCall RepairToolCallFunction, prepare PrepareStepFunction) (*AgentResult, error) {
			return a.Generate(ctx, AgentCall{Prompt: "test", RepairToolCall: perCall, PrepareStep: prepare})
		},
		"Stream": func(ctx context.Context, a Agent, perCall RepairToolCallFunction, prepare PrepareStepFunction) (*AgentResult, error) {
			return a.Stream(ctx, AgentStreamCall{Prompt: "test", RepairToolCall: perCall, PrepareStep: prepare})
		},
	}

	for name, run := range runs {
		t.Run(name+"/agent-level", func(t *testing.T) {
			t.Parallel()
			var agentCalled bool
			agent := NewAgent(newModel(),
				WithTools(&EchoTool{}),
				WithStopConditions(StepCountIs(1)),
				WithRepairToolCall(repairWith(`{"message":"agent"}`, &agentCalled)),
			)
			result, err := run(t.Context(), agent, nil, nil)
			require.NoError(t, err)
			require.True(t, agentCalled, "agent-level repair must run")
			tc := firstToolCall(t, result)
			require.False(t, tc.Invalid)
			require.Equal(t, `{"message":"agent"}`, tc.Input)
		})

		t.Run(name+"/per-call", func(t *testing.T) {
			t.Parallel()
			var callCalled bool
			agent := NewAgent(newModel(),
				WithTools(&EchoTool{}),
				WithStopConditions(StepCountIs(1)),
			)
			result, err := run(t.Context(), agent, repairWith(`{"message":"call"}`, &callCalled), nil)
			require.NoError(t, err)
			require.True(t, callCalled, "per-call repair must run")
			tc := firstToolCall(t, result)
			require.False(t, tc.Invalid)
			require.Equal(t, `{"message":"call"}`, tc.Input)
		})

		t.Run(name+"/per-call-overrides-agent", func(t *testing.T) {
			t.Parallel()
			var agentCalled, callCalled bool
			agent := NewAgent(newModel(),
				WithTools(&EchoTool{}),
				WithStopConditions(StepCountIs(1)),
				WithRepairToolCall(repairWith(`{"message":"agent"}`, &agentCalled)),
			)
			result, err := run(t.Context(), agent, repairWith(`{"message":"call"}`, &callCalled), nil)
			require.NoError(t, err)
			require.True(t, callCalled, "per-call repair must run")
			require.False(t, agentCalled, "agent-level repair must not run when per-call is set")
			tc := firstToolCall(t, result)
			require.Equal(t, `{"message":"call"}`, tc.Input)
		})

		t.Run(name+"/step-system-prompt", func(t *testing.T) {
			t.Parallel()
			stepSystem := "step system prompt"
			prepare := func(ctx context.Context, _ PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
				return ctx, PrepareStepResult{System: &stepSystem}, nil
			}
			var gotSystem string
			repair := func(_ context.Context, options ToolCallRepairOptions) (*ToolCallContent, error) {
				gotSystem = options.SystemPrompt
				c := options.OriginalToolCall
				c.Input = `{"message":"fixed"}`
				return &c, nil
			}
			agent := NewAgent(newModel(),
				WithSystemPrompt("agent system prompt"),
				WithTools(&EchoTool{}),
				WithStopConditions(StepCountIs(1)),
			)
			_, err := run(t.Context(), agent, repair, prepare)
			require.NoError(t, err)
			require.Equal(t, stepSystem, gotSystem)
		})
	}
}
