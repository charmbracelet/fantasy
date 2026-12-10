package openai

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

type terminalResponseTransport func(*http.Request) (*http.Response, error)

func (f terminalResponseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestAgentStreamKeepsNoTextTerminalStepAfterToolUse(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		raw  string
		want fantasy.FinishReason
	}{
		{"length", fantasy.FinishReasonLength},
		{"insufficient_system_resource", fantasy.FinishReasonError},
		{"content_filter", fantasy.FinishReasonContentFilter},
		{"unmapped_finish", fantasy.FinishReasonUnknown},
		{"stop", fantasy.FinishReasonStop},
	} {
		t.Run(test.raw, func(t *testing.T) {
			calls := 0
			httpClient := &http.Client{Transport: terminalResponseTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "/v1/chat/completions", req.URL.Path)
				firstText := `data: {"id":"chatcmpl-fw","object":"chat.completion.chunk","created":1711357598,"model":"gpt-3.5-turbo","choices":[{"index":0,"delta":{"role":"assistant","content":"Let me check."},"finish_reason":null}]}` + "\n\n"
				data := firstText + strings.Join(chatCompletionToolStream("tool_calls"), "")
				if calls == 2 {
					reqBytes, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.Contains(t, string(reqBytes), "echo-result-fixture")
					data = fmt.Sprintf(`data: {"id":"chatcmpl-terminal","object":"chat.completion.chunk","created":1711357598,"model":"gpt-3.5-turbo","choices":[{"index":0,"delta":{},"finish_reason":%q}]}`, test.raw) + "\n\n" +
						`data: {"id":"chatcmpl-terminal","object":"chat.completion.chunk","created":1711357598,"model":"gpt-3.5-turbo","choices":[],"usage":{"prompt_tokens":6,"completion_tokens":11,"total_tokens":17}}` + "\n\ndata: [DONE]\n\n"
				}
				return &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader(data)), Request: req,
				}, nil
			})}

			provider, err := New(WithAPIKey("fixture"), WithBaseURL("https://example.invalid/v1"), WithHTTPClient(httpClient))
			require.NoError(t, err)
			model, err := provider.LanguageModel(t.Context(), "gpt-3.5-turbo")
			require.NoError(t, err)
			tool := fantasy.NewAgentTool("f", "Return a fixed value", func(context.Context, struct {
				X int `json:"x"`
			}, fantasy.ToolCall,
			) (fantasy.ToolResponse, error) {
				return fantasy.ToolResponse{Content: "echo-result-fixture"}, nil
			})
			result, err := fantasy.NewAgent(model, fantasy.WithTools(tool)).Stream(t.Context(), fantasy.AgentStreamCall{Prompt: "test"})
			require.NoError(t, err)
			require.Equal(t, 2, calls)
			require.Len(t, result.Steps, 2)
			require.Equal(t, test.want, result.Steps[1].FinishReason)
			require.Equal(t, "Let me check.", result.Steps[0].Content.Text())
			if test.want == fantasy.FinishReasonStop {
				require.Equal(t, "Let me check.", result.Response.Content.Text())
				return
			}
			require.Len(t, result.Steps[1].Warnings, 1)
			require.Equal(t, test.raw, result.Steps[1].Warnings[0].RawFinishReason)
			require.Equal(t, result.Steps[1].Response, result.Response)
		})
	}
}
