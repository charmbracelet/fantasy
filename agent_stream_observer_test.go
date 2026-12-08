package fantasy

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStreamObserverFailureDoesNotRetryOrRefresh(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name               string
		observerStatus     int
		finishObserver     bool
		firstProviderRetry bool
	}{
		{name: "text delta", observerStatus: http.StatusServiceUnavailable},
		{name: "stream finish", observerStatus: http.StatusUnauthorized, finishObserver: true},
		{name: "after provider retry", observerStatus: http.StatusUnauthorized, firstProviderRetry: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			observerErr := &ProviderError{
				Message:         "observer failed",
				StatusCode:      test.observerStatus,
				ResponseHeaders: map[string]string{"retry-after-ms": "1"},
			}
			providerErr := &ProviderError{
				Message:         "provider unavailable",
				StatusCode:      http.StatusServiceUnavailable,
				ResponseHeaders: map[string]string{"retry-after-ms": "1"},
			}
			var requests, observations, refreshes, finished int
			var retries []*ProviderError
			var reported []error
			model := &mockLanguageModel{streamFunc: func(context.Context, Call) (StreamResponse, error) {
				requests++
				if test.firstProviderRetry && requests == 1 {
					return nil, providerErr
				}
				return slices.Values([]StreamPart{
					{Type: StreamPartTypeTextStart, ID: "text"},
					{Type: StreamPartTypeTextDelta, ID: "text", Delta: "hello"},
					{Type: StreamPartTypeTextEnd, ID: "text"},
					{Type: StreamPartTypeFinish, FinishReason: FinishReasonStop},
				}), nil
			}}
			observe := func() error {
				observations++
				if observations == 1 {
					return observerErr
				}
				return nil
			}
			call := AgentStreamCall{
				Prompt: "Say hello",
				OnRetry: func(err *ProviderError, _ time.Duration) {
					retries = append(retries, err)
				},
				OnAuthRefresh: func(context.Context, *ProviderError) error {
					refreshes++
					return nil
				},
				OnError:  func(err error) { reported = append(reported, err) },
				OnFinish: func(*AgentResult) { finished++ },
			}
			if test.finishObserver {
				call.OnStreamFinish = func(Usage, FinishReason, ProviderMetadata) error { return observe() }
			} else {
				call.OnTextDelta = func(string, string) error { return observe() }
			}

			result, err := NewAgent(model).Stream(t.Context(), call)
			require.Error(t, err)
			require.Same(t, observerErr, err)
			require.Nil(t, result)
			require.Equal(t, 1, observations)
			require.Zero(t, refreshes)
			require.Zero(t, finished)
			require.Len(t, reported, 1)
			require.Same(t, observerErr, reported[0])
			if test.firstProviderRetry {
				require.Equal(t, 2, requests)
				require.Equal(t, []*ProviderError{providerErr}, retries)
			} else {
				require.Equal(t, 1, requests)
				require.Empty(t, retries)
			}
		})
	}
}
