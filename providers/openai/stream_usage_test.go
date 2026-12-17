package openai

import (
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/internal/streamtest"
	openaisdk "github.com/charmbracelet/openai-go"
	"github.com/stretchr/testify/require"
)

func streamUsageModel(t *testing.T, url string, opts ...LanguageModelOption) fantasy.LanguageModel {
	t.Helper()
	provider, err := New(WithAPIKey("test-api-key"), WithBaseURL(url), WithLanguageModelOptions(opts...))
	require.NoError(t, err)
	model, err := provider.LanguageModel(t.Context(), "test-model")
	require.NoError(t, err)
	return model
}

func streamUsageMetadata(t *testing.T, metadata fantasy.ProviderMetadata) *ProviderMetadata {
	t.Helper()
	m, ok := metadata[Name].(*ProviderMetadata)
	require.True(t, ok, "missing openai provider metadata")
	return m
}

const acceptedPrediction = `,"completion_tokens_details":{"accepted_prediction_tokens":5}`

func TestStreamUsageSurvivesTrailingChunk(t *testing.T) {
	t.Parallel()

	url := streamtest.Serve(t, streamtest.TrailingFinish("Hello", acceptedPrediction, "")...)
	finish := streamtest.Finish(t, streamUsageModel(t, url))

	require.Equal(t, streamtest.WantUsage, finish.Usage)
	require.Equal(t, int64(5), streamUsageMetadata(t, finish.ProviderMetadata).AcceptedPredictionTokens,
		"usage metadata must not be wiped by the trailing chunk")
}

func TestStreamObjectUsageSurvivesTrailingChunk(t *testing.T) {
	t.Parallel()

	url := streamtest.Serve(t, streamtest.TrailingFinish(`{"answer":"hello"}`, acceptedPrediction, "")...)
	stream, err := streamUsageModel(t, url).StreamObject(t.Context(), fantasy.ObjectCall{
		Prompt: streamtest.Prompt,
		Schema: fantasy.Schema{
			Type:       "object",
			Properties: map[string]*fantasy.Schema{"answer": {Type: "string"}},
			Required:   []string{"answer"},
		},
	})
	require.NoError(t, err)

	var finishes []fantasy.ObjectStreamPart
	for _, part := range collectObjectStreamParts(stream) {
		require.NotEqual(t, fantasy.ObjectStreamPartTypeError, part.Type, "unexpected error: %v", part.Error)
		if part.Type == fantasy.ObjectStreamPartTypeFinish {
			finishes = append(finishes, part)
		}
	}
	require.Len(t, finishes, 1)
	require.Equal(t, streamtest.WantUsage, finishes[0].Usage)
	require.Equal(t, int64(5), streamUsageMetadata(t, finishes[0].ProviderMetadata).AcceptedPredictionTokens,
		"usage metadata must not be wiped by the trailing chunk")
}

// TestStreamUsageExplicitZero checks that a present usage object reporting
// zero counts is applied, replacing an earlier non-zero snapshot.
func TestStreamUsageExplicitZero(t *testing.T) {
	t.Parallel()

	var calls int
	hook := func(chunk openaisdk.ChatCompletionChunk, _ map[string]any, _ fantasy.ProviderMetadata) (fantasy.Usage, fantasy.ProviderMetadata) {
		if !chunk.JSON.Usage.Valid() {
			return fantasy.Usage{}, nil
		}
		calls++
		// The hook decides the result; a present usage object with zero
		// counts yields zero usage and no metadata.
		return fantasy.Usage{InputTokens: chunk.Usage.PromptTokens, OutputTokens: chunk.Usage.CompletionTokens, TotalTokens: chunk.Usage.TotalTokens}, nil
	}
	url := streamtest.Serve(t,
		streamtest.ContentChunk("Hello"),
		streamtest.UsageChunk(`{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}`, ""),
		streamtest.UsageChunk(`{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`, ""),
		streamtest.FinishChunk("stop"),
		streamtest.Done,
	)
	finish := streamtest.Finish(t, streamUsageModel(t, url, WithLanguageModelStreamUsageFunc(hook)))

	require.Equal(t, 2, calls)
	require.Equal(t, fantasy.Usage{}, finish.Usage, "explicit zero usage must replace the earlier snapshot")
}

// TestStreamUsageLastSnapshotWins checks that with several usage chunks the
// last one determines the reported usage.
func TestStreamUsageLastSnapshotWins(t *testing.T) {
	t.Parallel()

	url := streamtest.Serve(t,
		streamtest.ContentChunk("Hello"),
		streamtest.UsageChunk(`{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}`, ""),
		streamtest.UsageChunk(`{"prompt_tokens":17,"completion_tokens":227,"total_tokens":244}`, ""),
		streamtest.FinishChunk("stop"),
		streamtest.Done,
	)
	finish := streamtest.Finish(t, streamUsageModel(t, url))

	require.Equal(t, streamtest.WantUsage, finish.Usage)
}

// TestStreamUsageHookPairIsAtomic checks that the hook's (usage, metadata)
// result is stored as a pair: when a custom hook reports only one non-zero
// component on a chunk, the other component replaces the stored one too.
func TestStreamUsageHookPairIsAtomic(t *testing.T) {
	t.Parallel()

	t.Run("usage only", func(t *testing.T) {
		t.Parallel()
		// First usage chunk: usage and metadata. Second: usage only, so the
		// stored metadata must be replaced by nil rather than kept.
		hook := func(chunk openaisdk.ChatCompletionChunk, _ map[string]any, _ fantasy.ProviderMetadata) (fantasy.Usage, fantasy.ProviderMetadata) {
			if !chunk.JSON.Usage.Valid() {
				return fantasy.Usage{}, nil
			}
			usage := fantasy.Usage{TotalTokens: chunk.Usage.TotalTokens}
			if chunk.Usage.TotalTokens == 2 {
				return usage, fantasy.ProviderMetadata{Name: &ProviderMetadata{AcceptedPredictionTokens: 9}}
			}
			return usage, nil
		}
		url := streamtest.Serve(t,
			streamtest.ContentChunk("Hello"),
			streamtest.UsageChunk(`{"total_tokens":2}`, ""),
			streamtest.UsageChunk(`{"total_tokens":5}`, ""),
			streamtest.FinishChunk("stop"),
			streamtest.Done,
		)
		finish := streamtest.Finish(t, streamUsageModel(t, url, WithLanguageModelStreamUsageFunc(hook)))

		require.Equal(t, fantasy.Usage{TotalTokens: 5}, finish.Usage)
		// The default stream provider metadata func recreates an empty
		// openai entry; the prediction count from the first chunk is gone.
		require.Zero(t, streamUsageMetadata(t, finish.ProviderMetadata).AcceptedPredictionTokens)
	})

	t.Run("metadata only", func(t *testing.T) {
		t.Parallel()
		// First usage chunk: usage. Second (no usage object): metadata only,
		// so the stored usage must be replaced by zero rather than kept.
		hook := func(chunk openaisdk.ChatCompletionChunk, _ map[string]any, _ fantasy.ProviderMetadata) (fantasy.Usage, fantasy.ProviderMetadata) {
			if chunk.JSON.Usage.Valid() {
				return fantasy.Usage{TotalTokens: chunk.Usage.TotalTokens}, nil
			}
			if len(chunk.Choices) > 0 && chunk.Choices[0].FinishReason != "" {
				return fantasy.Usage{}, fantasy.ProviderMetadata{Name: &ProviderMetadata{AcceptedPredictionTokens: 9}}
			}
			return fantasy.Usage{}, nil
		}
		url := streamtest.Serve(t, streamtest.TrailingFinish("Hello", "", "")...)
		finish := streamtest.Finish(t, streamUsageModel(t, url, WithLanguageModelStreamUsageFunc(hook)))

		require.Equal(t, fantasy.Usage{}, finish.Usage)
		require.Equal(t, int64(9), streamUsageMetadata(t, finish.ProviderMetadata).AcceptedPredictionTokens)
	})
}
