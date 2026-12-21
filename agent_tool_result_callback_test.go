package fantasy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStreamingAgent_ToolResultCallbackFailureDoesNotRetryStep(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name             string
		parallel         bool
		providerExecuted bool
		err              error
	}{
		{name: "sequential transport-like callback failure", err: &net.OpError{
			Op: "write", Net: "tcp", Err: errors.New("persisting tool result failed"),
		}},
		{name: "parallel authentication-like callback failure", parallel: true, err: &ProviderError{
			Message: "result store refused callback", StatusCode: http.StatusUnauthorized,
		}},
		{name: "provider result authentication-like callback failure", providerExecuted: true, err: &ProviderError{
			Message: "result store refused callback", StatusCode: http.StatusUnauthorized,
		}},
		{name: "successful callback control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var modelCalls, toolRuns, callbacks atomic.Int32
			model := &mockLanguageModel{streamFunc: func(context.Context, Call) (StreamResponse, error) {
				n := modelCalls.Add(1)
				return func(yield func(StreamPart) bool) {
					if n != 1 {
						yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonStop})
						return
					}
					if !yield(StreamPart{
						Type: StreamPartTypeToolCall, ID: "call-1", ToolCallName: "fixture",
						ToolCallInput: `{}`, ProviderExecuted: tc.providerExecuted,
					}) {
						return
					}
					if tc.providerExecuted && !yield(StreamPart{
						Type: StreamPartTypeToolResult, ID: "call-1", ToolCallName: "fixture", ProviderExecuted: true,
					}) {
						return
					}
					yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonToolCalls})
				}, nil
			}}
			toolFunc := func(context.Context, struct{}, ToolCall) (ToolResponse, error) {
				toolRuns.Add(1)
				return NewTextResponse("completed"), nil
			}
			var tool AgentTool
			if tc.parallel {
				tool = NewParallelAgentTool("fixture", "Return a fixture result.", toolFunc)
			} else {
				tool = NewAgentTool("fixture", "Return a fixture result.", toolFunc)
			}
			var retries, refreshes int
			var observedErr error
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			_, err := NewAgent(model, WithTools(tool)).Stream(ctx, AgentStreamCall{
				Prompt: "Run the fixture.",
				OnToolResult: func(result ToolResultContent) error {
					if result.ToolCallID == "call-1" && result.ProviderExecuted == tc.providerExecuted {
						callbacks.Add(1)
					}
					return tc.err
				},
				OnRetry: func(*ProviderError, time.Duration) { retries++ },
				OnAuthRefresh: func(context.Context, *ProviderError) error {
					refreshes++
					return nil
				},
				OnError: func(err error) { observedErr = err },
			})
			wantRuns := int32(1)
			if tc.providerExecuted {
				wantRuns = 0
			}
			require.Equal(t, wantRuns, toolRuns.Load())
			require.Equal(t, int32(1), callbacks.Load())
			require.Zero(t, retries)
			require.Zero(t, refreshes)
			if tc.err == nil {
				require.NoError(t, err)
				require.NoError(t, observedErr)
				require.Equal(t, int32(2), modelCalls.Load())
			} else {
				require.ErrorIs(t, err, tc.err)
				require.ErrorIs(t, observedErr, tc.err)
				require.Equal(t, int32(1), modelCalls.Load())
			}
		})
	}
}

func TestStreamingAgent_ParallelToolResultReturnsErrorInCallOrder(t *testing.T) {
	t.Parallel()

	secondCallback := make(chan struct{})
	firstErr := errors.New("first result failed")
	secondErr := errors.New("second result failed")
	var modelCalls atomic.Int32
	model := &mockLanguageModel{streamFunc: func(context.Context, Call) (StreamResponse, error) {
		n := modelCalls.Add(1)
		return func(yield func(StreamPart) bool) {
			if n != 1 {
				yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonStop})
				return
			}
			for _, id := range []string{"first", "second"} {
				if !yield(StreamPart{Type: StreamPartTypeToolCall, ID: id, ToolCallName: "fixture", ToolCallInput: `{}`}) {
					return
				}
			}
			yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonToolCalls})
		}, nil
	}}
	tool := NewParallelAgentTool("fixture", "Return a fixture result.",
		func(ctx context.Context, _ struct{}, call ToolCall) (ToolResponse, error) {
			if call.ID == "first" {
				select {
				case <-secondCallback:
				case <-ctx.Done():
					return ToolResponse{}, ctx.Err()
				}
			}
			return NewTextResponse("completed"), nil
		})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	_, err := NewAgent(model, WithTools(tool)).Stream(ctx, AgentStreamCall{
		Prompt: "Run the fixture twice.",
		OnToolResult: func(result ToolResultContent) error {
			if result.ToolCallID == "second" {
				close(secondCallback)
				return secondErr
			}
			return firstErr
		},
	})
	require.ErrorIs(t, err, firstErr)
	require.Equal(t, int32(1), modelCalls.Load())
}
