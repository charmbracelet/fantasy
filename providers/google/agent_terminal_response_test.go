package google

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

type terminalAgentTransport func(*http.Request) (*http.Response, error)

func (f terminalAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestAgentStreamKeepsGoogleOtherAfterToolUse(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw  string
		want fantasy.FinishReason
	}{
		{"OTHER", fantasy.FinishReasonOther},
		{"STOP", fantasy.FinishReasonStop},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			modelCalls, toolCalls := 0, 0
			client := &http.Client{Transport: terminalAgentTransport(func(req *http.Request) (*http.Response, error) {
				modelCalls++
				require.Equal(t, "example.invalid", req.URL.Host)
				require.True(t, strings.HasSuffix(req.URL.Path, ":streamGenerateContent"), req.URL.Path)

				var payload string
				switch modelCalls {
				case 1:
					payload = `{"candidates":[{"content":{"role":"model","parts":[{"text":"Let me check."},{"functionCall":{"name":"echo","args":{"value":"fixture"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":4,"totalTokenCount":9}}`
				case 2:
					body, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.Contains(t, string(body), "functionResponse")
					require.Contains(t, string(body), "echo-result-fixture")
					payload = fmt.Sprintf(`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":%q}],"usageMetadata":{"promptTokenCount":17,"totalTokenCount":17}}`, tc.raw)
				default:
					t.Fatalf("unexpected request %d", modelCalls)
				}

				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader("data: " + payload + "\r\n\r\n")),
					Request:    req,
				}, nil
			})}
			p, err := New(
				WithVertex("test-project", "us-central1"),
				WithSkipAuth(true),
				WithBaseURL("https://example.invalid"),
				WithHTTPClient(client),
			)
			require.NoError(t, err)
			model, err := p.LanguageModel(t.Context(), "gemini-2.5-flash")
			require.NoError(t, err)

			type echoInput struct {
				Value string `json:"value"`
			}
			tool := fantasy.NewAgentTool("echo", "Return a fixed value", func(_ context.Context, in echoInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
				toolCalls++
				require.Equal(t, "fixture", in.Value)
				return fantasy.ToolResponse{Content: "echo-result-fixture"}, nil
			})

			result, err := fantasy.NewAgent(model, fantasy.WithTools(tool)).Stream(t.Context(), fantasy.AgentStreamCall{Prompt: "test"})
			require.NoError(t, err)
			require.Equal(t, 2, modelCalls)
			require.Equal(t, 1, toolCalls)
			require.Len(t, result.Steps, 2)
			require.Equal(t, "Let me check.", result.Steps[0].Content.Text())
			require.Equal(t, fantasy.FinishReasonToolCalls, result.Steps[0].FinishReason)
			require.Equal(t, tc.want, result.Steps[1].FinishReason)
			require.EqualValues(t, 17, result.Steps[1].Usage.TotalTokens)
			require.Empty(t, result.Steps[1].Content.Text())
			if tc.want == fantasy.FinishReasonStop {
				require.Equal(t, result.Steps[0].Response, result.Response)
				return
			}
			require.Equal(t, result.Steps[1].Response, result.Response)
		})
	}
}
