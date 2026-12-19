package anthropic

import (
	"context"
	"encoding/json"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestGenerate_TotalTokensIncludesCache(t *testing.T) {
	t.Parallel()

	resp := mockAnthropicGenerateResponse()
	usage := resp["usage"].(map[string]any)
	usage["input_tokens"] = 5
	usage["output_tokens"] = 2
	usage["cache_creation_input_tokens"] = 100
	usage["cache_read_input_tokens"] = 1000

	server, _ := newAnthropicJSONServer(resp)
	defer server.Close()

	provider, err := New(WithAPIKey("test-api-key"), WithBaseURL(server.URL))
	require.NoError(t, err)
	model, err := provider.LanguageModel(context.Background(), "claude-sonnet-4-20250514")
	require.NoError(t, err)

	got, err := model.Generate(context.Background(), fantasy.Call{Prompt: testPrompt()})
	require.NoError(t, err)
	require.Equal(t, int64(5), got.Usage.InputTokens)
	require.Equal(t, int64(100), got.Usage.CacheCreationTokens)
	require.Equal(t, int64(1000), got.Usage.CacheReadTokens)
	require.Equal(t, int64(1107), got.Usage.TotalTokens)
}

func TestStream_TotalTokensIncludesCache(t *testing.T) {
	t.Parallel()

	server, _ := newAnthropicStreamingServer([]string{
		anthropicSSEEvent("message_start", `{"type":"message_start","message":{"id":"msg_cache","type":"message","role":"assistant","model":"claude-sonnet-4-20250514","content":[],"stop_reason":null,"usage":{"input_tokens":5,"output_tokens":0,"cache_creation_input_tokens":100,"cache_read_input_tokens":1000}}}`),
		anthropicSSEEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		anthropicSSEEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`),
		anthropicSSEEvent("content_block_stop", `{"type":"content_block_stop","index":0}`),
		anthropicSSEEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}`),
		anthropicSSEEvent("message_stop", `{"type":"message_stop"}`),
	})
	defer server.Close()

	provider, err := New(WithAPIKey("test-api-key"), WithBaseURL(server.URL))
	require.NoError(t, err)
	model, err := provider.LanguageModel(context.Background(), "claude-sonnet-4-20250514")
	require.NoError(t, err)

	stream, err := model.Stream(context.Background(), fantasy.Call{Prompt: testPrompt()})
	require.NoError(t, err)

	var finish *fantasy.StreamPart
	stream(func(p fantasy.StreamPart) bool {
		if p.Type == fantasy.StreamPartTypeFinish {
			p := p
			finish = &p
		}
		return true
	})
	require.NotNil(t, finish)
	require.Equal(t, int64(1000), finish.Usage.CacheReadTokens)
	require.Equal(t, int64(1107), finish.Usage.TotalTokens)
}

func TestGenerate_ReportsCacheWritesByTTL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name                 string
		written5m, written1h int
		want                 fantasy.ProviderMetadata
	}{
		{
			name:      "both ttls",
			written5m: 100,
			written1h: 200,
			want:      fantasy.ProviderMetadata{Name: &ProviderMetadata{CacheCreation5mTokens: 100, CacheCreation1hTokens: 200}},
		},
		{
			name:      "five minutes only",
			written5m: 100,
			want:      fantasy.ProviderMetadata{Name: &ProviderMetadata{CacheCreation5mTokens: 100}},
		},
		{
			name:      "one hour only",
			written1h: 200,
			want:      fantasy.ProviderMetadata{Name: &ProviderMetadata{CacheCreation1hTokens: 200}},
		},
		{name: "no writes", want: fantasy.ProviderMetadata{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			resp := mockAnthropicGenerateResponse()
			usage := resp["usage"].(map[string]any)
			usage["cache_creation_input_tokens"] = tc.written5m + tc.written1h
			usage["cache_creation"] = map[string]any{"ephemeral_5m_input_tokens": tc.written5m, "ephemeral_1h_input_tokens": tc.written1h}

			server, _ := newAnthropicJSONServer(resp)
			defer server.Close()

			provider, err := New(WithAPIKey("test-api-key"), WithBaseURL(server.URL))
			require.NoError(t, err)
			model, err := provider.LanguageModel(context.Background(), "claude-sonnet-4-20250514")
			require.NoError(t, err)

			got, err := model.Generate(context.Background(), fantasy.Call{Prompt: testPrompt()})
			require.NoError(t, err)
			require.Equal(t, tc.want, got.ProviderMetadata)
		})
	}
}

func TestStream_ReportsCacheWritesByTTL(t *testing.T) {
	t.Parallel()

	// The split arrives in message_start. message_delta may report a larger
	// total, which stays authoritative without dropping the split.
	cases := []struct {
		name       string
		deltaUsage string
		wantTotal  int64
	}{
		{name: "total from message start", deltaUsage: `{"output_tokens":2}`, wantTotal: 300},
		{name: "total grows in message delta", deltaUsage: `{"output_tokens":2,"cache_creation_input_tokens":900}`, wantTotal: 900},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newAnthropicStreamingServer([]string{
				anthropicSSEEvent("message_start", `{"type":"message_start","message":{"id":"msg_cache","type":"message","role":"assistant","model":"claude-sonnet-4-20250514","content":[],"stop_reason":null,"usage":{"input_tokens":5,"output_tokens":0,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200},"cache_read_input_tokens":0}}}`),
				anthropicSSEEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
				anthropicSSEEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`),
				anthropicSSEEvent("content_block_stop", `{"type":"content_block_stop","index":0}`),
				anthropicSSEEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":`+tc.deltaUsage+`}`),
				anthropicSSEEvent("message_stop", `{"type":"message_stop"}`),
			})
			defer server.Close()

			provider, err := New(WithAPIKey("test-api-key"), WithBaseURL(server.URL))
			require.NoError(t, err)
			model, err := provider.LanguageModel(context.Background(), "claude-sonnet-4-20250514")
			require.NoError(t, err)

			stream, err := model.Stream(context.Background(), fantasy.Call{Prompt: testPrompt()})
			require.NoError(t, err)

			var finish *fantasy.StreamPart
			stream(func(p fantasy.StreamPart) bool {
				if p.Type == fantasy.StreamPartTypeFinish {
					finish = &p
				}
				return true
			})
			require.NotNil(t, finish)
			require.Equal(t, tc.wantTotal, finish.Usage.CacheCreationTokens)
			require.Equal(t, &ProviderMetadata{CacheCreation5mTokens: 100, CacheCreation1hTokens: 200}, finish.ProviderMetadata[Name])
		})
	}
}

func TestProviderMetadata_RoundTripsThroughJSON(t *testing.T) {
	t.Parallel()

	meta := fantasy.ProviderMetadata{Name: &ProviderMetadata{CacheCreation5mTokens: 1, CacheCreation1hTokens: 2}}
	data, err := json.Marshal(meta)
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	got, err := fantasy.UnmarshalProviderMetadata(raw)
	require.NoError(t, err)
	require.Equal(t, meta, got)
}
