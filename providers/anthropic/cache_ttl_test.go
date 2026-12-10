package anthropic

import (
	"context"
	"encoding/json"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestGenerate_SendsCacheControlTTL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ttl  CacheTTL
		want map[string]any
	}{
		{name: "default ttl is omitted", want: map[string]any{"type": "ephemeral"}},
		{name: "one hour ttl is sent", ttl: CacheTTL1h, want: map[string]any{"type": "ephemeral", "ttl": "1h"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			server, calls := newAnthropicJSONServer(mockAnthropicGenerateResponse())
			defer server.Close()

			provider, err := New(WithAPIKey("test-api-key"), WithBaseURL(server.URL))
			require.NoError(t, err)
			model, err := provider.LanguageModel(context.Background(), "claude-sonnet-4-20250514")
			require.NoError(t, err)

			cache := NewProviderCacheControlOptions(&ProviderCacheControlOptions{
				CacheControl: CacheControl{Type: "ephemeral", TTL: tc.ttl},
			})
			_, err = model.Generate(context.Background(), fantasy.Call{
				Prompt: fantasy.Prompt{
					{
						Role:            fantasy.MessageRoleSystem,
						Content:         []fantasy.MessagePart{fantasy.TextPart{Text: "system"}},
						ProviderOptions: cache,
					},
					{
						Role: fantasy.MessageRoleUser,
						Content: []fantasy.MessagePart{
							fantasy.TextPart{Text: "hello", ProviderOptions: cache},
							fantasy.FilePart{MediaType: "image/png", Data: []byte("png"), ProviderOptions: cache},
							fantasy.FilePart{MediaType: "application/pdf", Data: []byte("pdf"), ProviderOptions: cache},
							fantasy.FilePart{MediaType: "text/plain", Data: []byte("notes"), ProviderOptions: cache},
						},
					},
					{
						Role: fantasy.MessageRoleAssistant,
						Content: []fantasy.MessagePart{
							fantasy.TextPart{Text: "looking", ProviderOptions: cache},
							fantasy.ToolCallPart{
								ToolCallID:      "call_1",
								ToolName:        "lookup",
								Input:           `{}`,
								ProviderOptions: cache,
							},
						},
					},
					{
						Role: fantasy.MessageRoleTool,
						Content: []fantasy.MessagePart{fantasy.ToolResultPart{
							ToolCallID: "call_1",
							Output:     fantasy.ToolResultOutputContentText{Text: "found"},
						}},
						ProviderOptions: cache,
					},
				},
				Tools: []fantasy.Tool{fantasy.FunctionTool{
					Name:            "lookup",
					InputSchema:     map[string]any{"type": "object"},
					ProviderOptions: cache,
				}},
			})
			require.NoError(t, err)

			markers := cacheControls(awaitAnthropicCall(t, calls).body)
			// System, user text, image, PDF, text document, assistant text,
			// tool use, tool result and tool definition.
			require.Len(t, markers, 9)
			for _, marker := range markers {
				require.Equal(t, tc.want, marker)
			}
		})
	}
}

func TestComputerUseToolJSON_SendsCacheControlTTL(t *testing.T) {
	t.Parallel()

	// The tool's args hold a CacheControl as built, and a map once the tool
	// has been through JSON.
	cases := []struct {
		name      string
		version   ComputerUseToolVersion
		roundTrip bool
	}{
		{name: "20250124 as built", version: ComputerUse20250124},
		{name: "20250124 after json", version: ComputerUse20250124, roundTrip: true},
		{name: "20251124 as built", version: ComputerUse20251124},
		{name: "20251124 after json", version: ComputerUse20251124, roundTrip: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tool := NewComputerUseTool(ComputerUseToolOptions{
				DisplayWidthPx:  1024,
				DisplayHeightPx: 768,
				ToolVersion:     tc.version,
				CacheControl:    &CacheControl{Type: "ephemeral", TTL: CacheTTL1h},
			}, noopComputerRun)
			pdt := tool.Definition()
			if tc.roundTrip {
				pdt = jsonRoundTripTool(t, tool)
			}
			data, err := computerUseToolJSON(pdt)
			require.NoError(t, err)
			var m map[string]any
			require.NoError(t, json.Unmarshal(data, &m))
			require.Equal(t, map[string]any{"type": "ephemeral", "ttl": "1h"}, m["cache_control"])
		})
	}
}

// cacheControls returns every cache_control object in a decoded request
// body.
func cacheControls(v any) []any {
	var out []any
	switch v := v.(type) {
	case map[string]any:
		for key, child := range v {
			if key == "cache_control" {
				out = append(out, child)
				continue
			}
			out = append(out, cacheControls(child)...)
		}
	case []any:
		for _, child := range v {
			out = append(out, cacheControls(child)...)
		}
	}
	return out
}
