package fantasy

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamingAgent_OnStepFinishError(t *testing.T) {
	t.Parallel()

	stepErr := errors.New("cannot save completed step")
	for _, tc := range []struct {
		name string
		tool bool
		fail bool
	}{
		{"terminal step fails", false, true},
		{"tool step fails", true, true},
		{"successful tool step continues", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var streams, tools, finishes int
			var observed []error
			model := &mockLanguageModel{streamFunc: func(context.Context, Call) (StreamResponse, error) {
				streams++
				reason := FinishReasonStop
				if tc.tool && streams == 1 {
					reason = FinishReasonToolCalls
				}
				return func(yield func(StreamPart) bool) {
					if reason == FinishReasonToolCalls && !yield(StreamPart{
						Type:          StreamPartTypeToolCall,
						ID:            "echo-1",
						ToolCallName:  "echo",
						ToolCallInput: `{"message":"hello"}`,
					}) {
						return
					}
					yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: reason})
				}, nil
			}}
			agent := NewAgent(model, WithTools(&trackingEchoTool{onExecute: func() { tools++ }}))
			result, err := agent.Stream(context.Background(), AgentStreamCall{
				Prompt: "test",
				OnStepFinish: func(StepResult) error {
					if tc.fail {
						return stepErr
					}
					return nil
				},
				OnError:  func(err error) { observed = append(observed, err) },
				OnFinish: func(*AgentResult) { finishes++ },
			})

			if !tc.fail {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Empty(t, observed)
				require.Equal(t, 2, streams)
				require.Equal(t, 1, tools)
				require.Equal(t, 1, finishes)
				return
			}

			require.ErrorIs(t, err, stepErr)
			require.Nil(t, result)
			require.Equal(t, []error{stepErr}, observed)
			require.Equal(t, 1, streams, "no further model request after the callback fails")
			require.Zero(t, finishes)
			if tc.tool {
				require.Equal(t, 1, tools)
			} else {
				require.Zero(t, tools)
			}
		})
	}
}
