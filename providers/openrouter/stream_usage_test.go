package openrouter

import (
	"testing"

	"charm.land/fantasy/providers/internal/streamtest"
	"charm.land/fantasy/providers/openai"
	"github.com/stretchr/testify/require"
)

// TestStreamUsageSurvivesTrailingChunk checks that a chunk without usage
// arriving after the usage chunk does not erase the usage or the OpenRouter
// usage metadata reported by languageModelStreamUsage.
func TestStreamUsageSurvivesTrailingChunk(t *testing.T) {
	t.Parallel()

	url := streamtest.Serve(t, streamtest.TrailingFinish("Hello", `,"cost":0.5`, `,"provider":"OpenAI"`)...)
	p, err := New(WithAPIKey("k"), func(o *options) {
		o.openaiOptions = append(o.openaiOptions, openai.WithBaseURL(url))
	})
	require.NoError(t, err)
	model, err := p.LanguageModel(t.Context(), "openai/gpt-4")
	require.NoError(t, err)

	finish := streamtest.Finish(t, model)
	require.Equal(t, streamtest.WantUsage, finish.Usage)

	metadata, ok := finish.ProviderMetadata[Name].(*ProviderMetadata)
	require.True(t, ok, "openrouter usage metadata must not be wiped by the trailing chunk")
	require.Equal(t, 0.5, metadata.Usage.Cost)
	require.Equal(t, `"OpenAI"`, metadata.Provider)
}
