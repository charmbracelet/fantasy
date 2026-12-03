package vercel

import (
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestIsVertexUpstream(t *testing.T) {
	tests := []struct {
		provider string
		want     bool
	}{
		{`"vertex"`, true},
		{`"google"`, false},
		{`"openai"`, false},
		{"", false},
		{"vertex", true}, // defensive: already-unquoted value
	}
	for _, tc := range tests {
		if got := isVertexUpstream(tc.provider); got != tc.want {
			t.Errorf("isVertexUpstream(%q) = %v, want %v", tc.provider, got, tc.want)
		}
	}
}

func TestLanguageModelToPrompt_TextFileBecomesTextPart(t *testing.T) {
	t.Parallel()

	prompt := fantasy.Prompt{{
		Role: fantasy.MessageRoleUser,
		Content: []fantasy.MessagePart{
			fantasy.TextPart{Text: "Read this"},
			fantasy.FilePart{
				MediaType: "text/markdown",
				Data:      []byte("# Title\nBody"),
				Filename:  "notes.md",
			},
		},
	}}

	messages, warnings := languageModelToPrompt(prompt, "", "test-model")

	require.Empty(t, warnings)
	require.Len(t, messages, 1)
	parts := messages[0].OfUser.Content.OfArrayOfContentParts
	require.Len(t, parts, 2)
	require.NotNil(t, parts[1].OfText)
	require.Equal(t, "# Title\nBody", parts[1].OfText.Text)
	require.Nil(t, parts[1].OfFile)
}
