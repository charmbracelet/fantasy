package anthropic

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExplicitAPIKeyIgnoresHostEnvironment(t *testing.T) {
	prompt := fantasy.Prompt{
		{
			Role:    fantasy.MessageRoleUser,
			Content: []fantasy.MessagePart{fantasy.TextPart{Text: "Hi"}},
		},
	}
	requestHeaders := func(t *testing.T, opts ...Option) http.Header {
		t.Helper()
		var headers http.Header
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			headers = r.Header.Clone()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(mockAnthropicGenerateResponse())
		}))
		defer server.Close()

		p, err := New(append([]Option{WithBaseURL(server.URL)}, opts...)...)
		require.NoError(t, err)
		model, err := p.LanguageModel(t.Context(), "claude-sonnet-4-20250514")
		require.NoError(t, err)
		_, err = model.Generate(t.Context(), fantasy.Call{Prompt: prompt})
		require.NoError(t, err)
		return headers
	}

	t.Run("ignores CLI profile workspace", func(t *testing.T) {
		configDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(configDir, "configs"), 0o755))
		require.NoError(t, os.WriteFile(
			filepath.Join(configDir, "configs", "default.json"),
			[]byte(`{"version":"1.0","authentication":{"type":"user_oauth"},"workspace_id":"wrkspc_host"}`),
			0o600,
		))
		t.Setenv("ANTHROPIC_CONFIG_DIR", configDir)
		t.Setenv("ANTHROPIC_API_KEY", "")
		t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
		t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "")

		headers := requestHeaders(t, WithAPIKey("explicit-key"))

		assert.Equal(t, "explicit-key", headers.Get("X-Api-Key"))
		assert.Empty(t, headers.Get("Anthropic-Workspace-Id"))
		assert.Empty(t, headers.Get("Authorization"))
	})

	t.Run("ignores ambient auth token", func(t *testing.T) {
		t.Setenv("ANTHROPIC_CONFIG_DIR", t.TempDir())
		t.Setenv("ANTHROPIC_API_KEY", "")
		t.Setenv("ANTHROPIC_AUTH_TOKEN", "ambient-token")
		t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "")

		headers := requestHeaders(t, WithAPIKey("explicit-key"))

		assert.Equal(t, "explicit-key", headers.Get("X-Api-Key"))
		assert.Empty(t, headers.Get("Authorization"))
	})

	t.Run("ignores ambient custom headers", func(t *testing.T) {
		t.Setenv("ANTHROPIC_CONFIG_DIR", t.TempDir())
		t.Setenv("ANTHROPIC_API_KEY", "")
		t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
		t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Ambient: leaked")

		headers := requestHeaders(t, WithAPIKey("explicit-key"))

		assert.Equal(t, "explicit-key", headers.Get("X-Api-Key"))
		assert.Empty(t, headers.Get("X-Ambient"))
	})

	t.Run("still loads environment credentials without an explicit key", func(t *testing.T) {
		t.Setenv("ANTHROPIC_CONFIG_DIR", t.TempDir())
		t.Setenv("ANTHROPIC_API_KEY", "ambient-key")
		t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
		t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "")

		headers := requestHeaders(t)

		assert.Equal(t, "ambient-key", headers.Get("X-Api-Key"))
	})
}
