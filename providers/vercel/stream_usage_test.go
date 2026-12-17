package vercel

import (
	"testing"

	"charm.land/fantasy/providers/internal/streamtest"
	"github.com/stretchr/testify/require"
)

// TestStreamUsageSurvivesTrailingChunk checks that a chunk without usage
// arriving after the usage chunk does not erase the usage or the Vercel
// metadata reported by languageModelStreamUsage.
func TestStreamUsageSurvivesTrailingChunk(t *testing.T) {
	t.Parallel()

	url := streamtest.Serve(t, streamtest.TrailingFinish("Hello", "", `,"provider":"openai"`)...)
	p, err := New(WithAPIKey("k"), WithBaseURL(url))
	require.NoError(t, err)
	model, err := p.LanguageModel(t.Context(), "openai/gpt-4")
	require.NoError(t, err)

	finish := streamtest.Finish(t, model)
	require.Equal(t, streamtest.WantUsage, finish.Usage)

	metadata, ok := finish.ProviderMetadata[Name].(*ProviderMetadata)
	require.True(t, ok, "vercel metadata must not be wiped by the trailing chunk")
	require.Equal(t, `"openai"`, metadata.Provider)
}
