package fantasy

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgent_RepairCallbackPrecedence(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"generate", "stream"} {
		for _, tc := range []struct {
			name      string
			input     string
			agent     bool
			call      bool
			finish    FinishReason
			wantValue string
			wantAgent int
			wantCall  int
			reject    string
		}{
			{"agent-default", `{}`, true, false, FinishReasonToolCalls, "agent", 1, 0, ""},
			{"call-only", `{}`, false, true, FinishReasonToolCalls, "call", 0, 1, ""},
			{"call-overrides-agent", `{}`, true, true, FinishReasonToolCalls, "call", 0, 1, ""},
			{"valid-input", `{"value":"original"}`, true, true, FinishReasonToolCalls, "original", 0, 0, ""},
			{"builtin-repair", `{"value":"builtin",}`, false, false, FinishReasonToolCalls, "builtin", 0, 0, ""},
			{"abnormal-finish", `{}`, true, true, FinishReasonLength, "", 0, 0, ""},
			{"agent-declines-repair", `{"value":"builtin",}`, true, false, FinishReasonToolCalls, "", 1, 0, "agent"},
			{"call-declines-repair", `{"value":"builtin",}`, true, true, FinishReasonToolCalls, "", 0, 1, "call"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				var fromAgent, fromCall int
				var executed []string
				makeRepair := func(value string, calls *int) RepairToolCallFunction {
					return func(ctx context.Context, opts ToolCallRepairOptions) (*ToolCallContent, error) {
						(*calls)++
						require.Equal(t, tc.input, opts.OriginalToolCall.Input)
						require.Error(t, opts.ValidationError)
						if value == tc.reject {
							return nil, errors.New("tool-call repair disabled")
						}
						repaired := opts.OriginalToolCall
						repaired.Input = `{"value":"` + value + `"}`
						return &repaired, nil
					}
				}
				tool := &mockTool{
					name:       "echo",
					parameters: map[string]any{"value": map[string]any{"type": "string"}},
					required:   []string{"value"},
					executeFunc: func(_ context.Context, call ToolCall) (ToolResponse, error) {
						var payload struct{ Value string }
						if err := json.Unmarshal([]byte(call.Input), &payload); err != nil {
							return ToolResponse{}, err
						}
						executed = append(executed, payload.Value)
						return NewTextResponse(payload.Value), nil
					},
				}
				model := &mockLanguageModel{
					generateFunc: func(context.Context, Call) (*Response, error) {
						return &Response{
							Content: []Content{ToolCallContent{
								ToolName: "echo", ToolCallID: "repair", Input: tc.input,
							}},
							FinishReason: tc.finish,
						}, nil
					},
					streamFunc: func(context.Context, Call) (StreamResponse, error) {
						return func(yield func(StreamPart) bool) {
							if yield(StreamPart{
								Type: StreamPartTypeToolCall, ID: "repair", ToolCallName: "echo", ToolCallInput: tc.input,
							}) {
								yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: tc.finish})
							}
						}, nil
					},
				}
				settings := []AgentOption{WithTools(tool)}
				if tc.agent {
					settings = append(settings, WithRepairToolCall(makeRepair("agent", &fromAgent)))
				}
				var callRepair RepairToolCallFunction
				if tc.call {
					callRepair = makeRepair("call", &fromCall)
				}
				agent := NewAgent(model, settings...)
				var result *AgentResult
				var err error
				if mode == "stream" {
					result, err = agent.Stream(ctx, AgentStreamCall{Prompt: "Echo a value", RepairToolCall: callRepair, StopWhen: []StopCondition{StepCountIs(1)}})
				} else {
					result, err = agent.Generate(ctx, AgentCall{Prompt: "Echo a value", RepairToolCall: callRepair, StopWhen: []StopCondition{StepCountIs(1)}})
				}
				require.NoError(t, err)
				require.Len(t, result.Steps, 1)
				if tc.reject != "" {
					assert.Empty(t, executed, "declined repair must not run the tool")
				}
				require.Equal(t, tc.wantAgent, fromAgent, "agent callback calls")
				require.Equal(t, tc.wantCall, fromCall, "per-call callback calls")
				if tc.reject != "" {
					calls := result.Steps[0].Content.ToolCalls()
					require.Len(t, calls, 1)
					require.True(t, calls[0].Invalid)
					require.Equal(t, tc.input, calls[0].Input)
				}
				if tc.wantValue == "" {
					if tc.reject == "" {
						require.Empty(t, executed)
					}
				} else {
					require.Equal(t, []string{tc.wantValue}, executed)
				}
			})
		}
	}
}
