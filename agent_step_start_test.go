package fantasy

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStreamingAgentOnStepStartError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		failStep int
		calls    int
		tools    int
	}{
		{name: "first step", failStep: 0, calls: 0, tools: 0},
		{name: "step after tool", failStep: 1, calls: 1, tools: 1},
		{name: "successful callbacks", failStep: -1, calls: 2, tools: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// A callback error must not enter provider retries, even if its
			// error looks like one the provider retry policy recognizes.
			stepErr := &ProviderError{
				StatusCode: http.StatusTooManyRequests,
				Message:    "could not record that the step started",
			}
			var starts []int
			var observed []error
			var requests, modelLookups, tools, retries, stepFinishes, finishes, agentFinishes int
			model := &mockLanguageModel{streamFunc: func(context.Context, Call) (StreamResponse, error) {
				requests++
				step := requests
				return func(yield func(StreamPart) bool) {
					reason := FinishReasonStop
					if step == 1 {
						reason = FinishReasonToolCalls
						if !yield(StreamPart{
							Type:          StreamPartTypeToolCall,
							ID:            "echo-1",
							ToolCallName:  "echo",
							ToolCallInput: `{"message":"one"}`,
						}) {
							return
						}
					}
					yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: reason})
				}, nil
			}}
			agent := NewAgent(model, WithTools(&trackingEchoTool{onExecute: func() { tools++ }}))
			maxRetries := 2
			result, err := agent.Stream(t.Context(), AgentStreamCall{
				Prompt:     "Stream two steps with an echo tool",
				MaxRetries: &maxRetries,
				ModelProvider: func() LanguageModel {
					modelLookups++
					return model
				},
				OnRetry: func(*ProviderError, time.Duration) { retries++ },
				OnStepStart: func(step int) error {
					starts = append(starts, step)
					if step == tc.failStep {
						return stepErr
					}
					return nil
				},
				OnStepFinish:  func(StepResult) error { stepFinishes++; return nil },
				OnFinish:      func(*AgentResult) { finishes++ },
				OnAgentFinish: func(*AgentResult) error { agentFinishes++; return nil },
				OnError:       func(err error) { observed = append(observed, err) },
			})

			require.Equal(t, tc.calls, requests)
			require.Equal(t, tc.calls, modelLookups)
			require.Equal(t, tc.tools, tools)
			require.Equal(t, tc.calls, stepFinishes)
			require.Zero(t, retries)
			if tc.failStep < 0 {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Len(t, result.Steps, 2)
				require.Empty(t, observed)
				require.Equal(t, []int{0, 1}, starts)
				require.Equal(t, 1, finishes)
				require.Equal(t, 1, agentFinishes)
				return
			}

			require.Same(t, stepErr, err)
			require.Nil(t, result)
			require.Len(t, observed, 1)
			require.Same(t, stepErr, observed[0])
			require.Len(t, starts, tc.failStep+1)
			require.Equal(t, tc.failStep, starts[tc.failStep])
			require.Zero(t, finishes)
			require.Zero(t, agentFinishes)
		})
	}
}
