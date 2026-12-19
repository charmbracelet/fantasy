package openaicompat

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func serveRawSSE(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func streamFrom(t *testing.T, body string) []fantasy.StreamPart {
	t.Helper()
	srv := serveRawSSE(t, body)
	provider, err := New(WithBaseURL(srv.URL), WithAPIKey("x"))
	require.NoError(t, err)
	lm, err := provider.LanguageModel(t.Context(), "m")
	require.NoError(t, err)
	return streamParts(t, lm, fantasy.Prompt{fantasy.NewUserMessage("hi")})
}

type streamedCall struct {
	id    string
	name  string
	input string
}

func (c streamedCall) String() string {
	return c.id + ":" + c.name + "=" + c.input
}

// collectCalls checks each call's start, delta, end, and ToolCall sequence
// (matching name and concatenated deltas, allowing "{}" when no deltas
// streamed) and returns the emitted calls and finish reason.
func collectCalls(t *testing.T, parts []fantasy.StreamPart) ([]string, fantasy.FinishReason) {
	t.Helper()

	type progress struct {
		name   string
		deltas string
		ended  bool
		called bool
	}

	var (
		calls  []string
		finish fantasy.FinishReason
	)
	seen := map[string]*progress{}

	for _, p := range parts {
		switch p.Type {
		case fantasy.StreamPartTypeError:
			t.Fatalf("stream error: %v", p.Error)

		case fantasy.StreamPartTypeToolInputStart:
			require.NotContains(t, seen, p.ID, "second ToolInputStart for %s", p.ID)
			seen[p.ID] = &progress{name: p.ToolCallName}

		case fantasy.StreamPartTypeToolInputDelta:
			c := seen[p.ID]
			require.NotNil(t, c, "ToolInputDelta before ToolInputStart for %s", p.ID)
			require.False(t, c.ended, "ToolInputDelta after ToolInputEnd for %s", p.ID)
			c.deltas += p.Delta

		case fantasy.StreamPartTypeToolInputEnd:
			c := seen[p.ID]
			require.NotNil(t, c, "ToolInputEnd before ToolInputStart for %s", p.ID)
			require.False(t, c.ended, "second ToolInputEnd for %s", p.ID)
			c.ended = true

		case fantasy.StreamPartTypeToolCall:
			c := seen[p.ID]
			require.NotNil(t, c, "ToolCall before ToolInputStart for %s", p.ID)
			require.True(t, c.ended, "ToolCall before ToolInputEnd for %s", p.ID)
			require.False(t, c.called, "second ToolCall for %s", p.ID)
			c.called = true

			require.Equal(t, c.name, p.ToolCallName, "ToolCall name differs from ToolInputStart for %s", p.ID)
			if c.deltas != "" || p.ToolCallInput != "{}" {
				require.Equal(t, c.deltas, p.ToolCallInput, "streamed input deltas differ from the final input for %s", p.ID)
			}
			calls = append(calls, streamedCall{id: p.ID, name: p.ToolCallName, input: p.ToolCallInput}.String())

		case fantasy.StreamPartTypeFinish:
			finish = p.FinishReason
		}
	}

	for id, c := range seen {
		require.True(t, c.called, "no ToolCall for %s", id)
	}
	return calls, finish
}

func TestStream_UnindexedGeminiParallelToolCalls(t *testing.T) {
	t.Parallel()

	// Fixture models a stream where each parallel tool call arrives whole in
	// its own chunk with a unique id, no index field, and a trailing "stop"
	// finish reason.
	capture, err := os.ReadFile("testdata/gemini_parallel_unindexed.sse")
	require.NoError(t, err)

	calls, finish := collectCalls(t, streamFrom(t, string(capture)))

	require.Equal(t, []string{
		`call_6886726613787760133:get_weather={"city":"Paris"}`,
		`call_6886726613787759528:get_weather={"city":"Tokyo"}`,
		`call_6886726613787761809:get_weather={"city":"Lima"}`,
	}, calls)
	require.Equal(t, fantasy.FinishReasonStop, finish)
}

func TestStream_UnindexedToolCallShapes(t *testing.T) {
	t.Parallel()

	chunk := func(toolCalls string) string {
		return `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[` + toolCalls + `]}}]}` + "\n\n"
	}
	const end = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"

	tests := []struct {
		name   string
		chunks []string
		want   []string
	}{
		{
			name: "two calls in one chunk",
			chunks: []string{
				chunk(`{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}},{"id":"b","type":"function","function":{"name":"f","arguments":"{\"x\":2}"}}`),
			},
			want: []string{`a:f={"x":1}`, `b:f={"x":2}`},
		},
		{
			name: "calls with empty ids stay separate",
			chunks: []string{
				chunk(`{"id":"","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}`),
				chunk(`{"id":"","type":"function","function":{"name":"f","arguments":"{\"x\":2}"}}`),
			},
			want: []string{`tool-call-0:f={"x":1}`, `tool-call-1:f={"x":2}`},
		},
		{
			name: "fragments without id or name after an opener",
			chunks: []string{
				chunk(`{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":"}}`),
				chunk(`{"function":{"arguments":"1}"}}`),
			},
			want: []string{`a:f={"x":1}`},
		},
		{
			name: "fragments repeating the id and name",
			chunks: []string{
				chunk(`{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":"}}`),
				chunk(`{"id":"a","type":"function","function":{"name":"f","arguments":"1}"}}`),
			},
			want: []string{`a:f={"x":1}`},
		},
		{
			name: "indexed opener followed by index-less fragments",
			chunks: []string{
				chunk(`{"index":0,"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":"}}`),
				chunk(`{"function":{"arguments":"1}"}}`),
			},
			want: []string{`a:f={"x":1}`},
		},
		{
			name: "different id while the latest arguments are incomplete",
			chunks: []string{
				chunk(`{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":"}}`),
				chunk(`{"id":"b","type":"function","function":{"name":"g","arguments":"{\"y\":"}}`),
				chunk(`{"function":{"arguments":"2}"}}`),
			},
			want: []string{`a:f={"x":`, `b:g={"y":2}`},
		},
		{
			name: "named id-less entry after a name-only opener starts a new call",
			chunks: []string{
				chunk(`{"type":"function","function":{"name":"f","arguments":""}}`),
				chunk(`{"type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}`),
			},
			want: []string{`tool-call-0:f={}`, `tool-call-1:f={"x":1}`},
		},
		{
			name: "nameless fragments routed by id to openers with empty arguments",
			chunks: []string{
				chunk(`{"id":"a","type":"function","function":{"name":"f","arguments":""}}`),
				chunk(`{"id":"b","type":"function","function":{"name":"f","arguments":""}}`),
				chunk(`{"id":"a","function":{"arguments":"{\"x\":1}"}}`),
				chunk(`{"id":"b","function":{"arguments":"{\"x\":2}"}}`),
			},
			want: []string{`a:f={"x":1}`, `b:f={"x":2}`},
		},
		{
			name: "named id-less calls with empty arguments stay separate",
			chunks: []string{
				chunk(`{"type":"function","function":{"name":"now","arguments":""}}`),
				chunk(`{"type":"function","function":{"name":"now","arguments":""}}`),
			},
			want: []string{`tool-call-0:now={}`, `tool-call-1:now={}`},
		},
		{
			// Documented limit: id-less fragments repeating the name split into separate calls.
			name: "id-less fragment repeating the name starts a new call",
			chunks: []string{
				chunk(`{"type":"function","function":{"name":"f","arguments":"{\"x\":"}}`),
				chunk(`{"type":"function","function":{"name":"f","arguments":"1}"}}`),
			},
			want: []string{`tool-call-0:f={"x":`, `tool-call-1:f=1}`},
		},
		{
			name: "empty indexed delta does not become the latest call",
			chunks: []string{
				chunk(`{"index":0,"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":"}}`),
				chunk(`{"index":1,"id":"b","type":"function","function":{"name":"g","arguments":"{\"y\":"}}`),
				chunk(`{"index":0,"function":{"arguments":""}}`),
				chunk(`{"function":{"arguments":"2}"}}`),
				chunk(`{"index":0,"function":{"arguments":"1}"}}`),
			},
			want: []string{`a:f={"x":1}`, `b:g={"y":2}`},
		},
		{
			name: "skipped empty entry consumes no fallback number",
			chunks: []string{
				chunk(`{}`),
				chunk(`{"type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}`),
			},
			want: []string{`tool-call-0:f={"x":1}`},
		},
		{
			name: "matching id continues after complete arguments and ignores the name",
			chunks: []string{
				chunk(`{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}`),
				chunk(`{"id":"a","type":"function","function":{"name":"g","arguments":" "}}`),
			},
			want: []string{`a:f={"x":1} `},
		},
		{
			name: "nameless entry with a new id continues the latest call",
			chunks: []string{
				chunk(`{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":"}}`),
				chunk(`{"id":"frag1","function":{"arguments":"1}"}}`),
			},
			want: []string{`a:f={"x":1}`},
		},
		{
			name: "nameless whitespace after complete arguments continues the latest call",
			chunks: []string{
				chunk(`{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}`),
				chunk(`{"function":{"arguments":" "}}`),
			},
			want: []string{`a:f={"x":1} `},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			calls, finish := collectCalls(t, streamFrom(t, strings.Join(tt.chunks, "")+end))

			require.Equal(t, tt.want, calls)
			require.Equal(t, fantasy.FinishReasonStop, finish)
		})
	}
}

// TestStream_UnindexedToolCallWireIDs checks routing by provider-sent id when
// ids repeat across calls; it compares emitted ToolCall parts directly because
// collectCalls requires unique ids.
func TestStream_UnindexedToolCallWireIDs(t *testing.T) {
	t.Parallel()

	chunk := func(toolCalls string) string {
		return `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[` + toolCalls + `]}}]}` + "\n\n"
	}
	const end = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"

	tests := []struct {
		name   string
		chunks []string
		want   []string
	}{
		{
			name: "wire id equal to a fallback id starts a new call",
			chunks: []string{
				chunk(`{"index":1,"type":"function","function":{"name":"first","arguments":"{\"x\":1}"}}`),
				chunk(`{"id":"tool-call-1","type":"function","function":{"name":"second","arguments":"{\"y\":2}"}}`),
			},
			want: []string{`tool-call-1:second={"y":2}`, `tool-call-1:first={"x":1}`},
		},
		{
			name: "duplicate wire id routes to the first call created with it",
			chunks: []string{
				chunk(`{"index":0,"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":"}}`),
				chunk(`{"index":1,"id":"a","type":"function","function":{"name":"g","arguments":"{\"y\":2}"}}`),
				chunk(`{"id":"a","function":{"arguments":"1}"}}`),
			},
			want: []string{`a:f={"x":1}`, `a:g={"y":2}`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls []string
			for _, p := range streamFrom(t, strings.Join(tt.chunks, "")+end) {
				switch p.Type {
				case fantasy.StreamPartTypeError:
					t.Fatalf("stream error: %v", p.Error)
				case fantasy.StreamPartTypeToolCall:
					calls = append(calls, streamedCall{id: p.ID, name: p.ToolCallName, input: p.ToolCallInput}.String())
				}
			}
			require.Equal(t, tt.want, calls)
		})
	}
}
