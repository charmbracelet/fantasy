package openrouter

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"
	"github.com/stretchr/testify/require"
)

// newBodyServer answers like chat completions. It hands back each request
// body it saw.
func newBodyServer() (*httptest.Server, <-chan map[string]any) {
	bodies := make(chan map[string]any, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies <- body
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mockOpenAIResponse())
	}))
	return server, bodies
}

func generateWith(t *testing.T, opts *ProviderOptions) map[string]any {
	t.Helper()
	server, bodies := newBodyServer()
	defer server.Close()
	provider, err := New(WithAPIKey("k"), func(o *options) {
		o.openaiOptions = append(o.openaiOptions, openai.WithBaseURL(server.URL))
	})
	require.NoError(t, err)
	model, err := provider.LanguageModel(t.Context(), "microsoft/phi-4")
	require.NoError(t, err)
	call := fantasy.Call{Prompt: fantasy.Prompt{fantasy.NewUserMessage("Hi")}}
	if opts != nil {
		call.ProviderOptions = NewProviderOptions(opts)
	}
	_, err = model.Generate(t.Context(), call)
	require.NoError(t, err)
	select {
	case body := <-bodies:
		return body
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the request")
		return nil
	}
}

func TestContextCompression(t *testing.T) {
	t.Parallel()

	on, off := true, false
	tests := map[string]struct {
		options *ProviderOptions
		want    any
	}{
		"on":                 {&ProviderOptions{ContextCompression: &on}, []any{map[string]any{"id": "context-compression"}}},
		"off":                {&ProviderOptions{ContextCompression: &off}, []any{map[string]any{"id": "context-compression", "enabled": false}}},
		"left to openrouter": {&ProviderOptions{}, nil},
		"no options":         {nil, nil},
		// ExtraBody wins, as it does for every field
		"extra body overrides": {&ProviderOptions{ContextCompression: &on, ExtraBody: map[string]any{"plugins": []any{}}}, []any{}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := generateWith(t, tt.options)
			if tt.want == nil {
				require.NotContains(t, body, "plugins")
				return
			}
			require.Equal(t, tt.want, body["plugins"])
		})
	}
}

func TestParseOptions_ContextCompression(t *testing.T) {
	t.Parallel()

	var config map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"context_compression":false}`), &config))
	options, err := ParseOptions(config)
	require.NoError(t, err)
	require.NotNil(t, options.ContextCompression)
	require.False(t, *options.ContextCompression)
}
