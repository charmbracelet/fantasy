// Package streamtest provides chat-completions SSE fixtures and a harness for
// stream tests shared by the providers built on the openai package
// (openai, openaicompat, openrouter, vercel).
//
// The fixtures are raw SSE lines so a test pins exactly what the provider
// sends; each provider package only constructs its model and asserts its own
// metadata.
package streamtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

// WantUsage is the usage the default hooks derive from the counts in
// [TrailingFinish]'s usage chunk.
var WantUsage = fantasy.Usage{InputTokens: 17, OutputTokens: 227, TotalTokens: 244}

// Chunk returns one SSE event for a chat.completion.chunk whose remaining
// root fields are given by fields, e.g. `"choices":[],"usage":{...}`.
func Chunk(fields string) string {
	return `data: {"id":"chatcmpl-streamtest","object":"chat.completion.chunk","created":1702657020,"model":"test-model",` + fields + "}\n\n"
}

// ContentChunk returns a chunk carrying an assistant content delta.
func ContentChunk(text string) string {
	content, _ := json.Marshal(text)
	return Chunk(`"choices":[{"index":0,"delta":{"role":"assistant","content":` + string(content) + `},"finish_reason":null}]`)
}

// UsageChunk returns a usage-only chunk (no choices). usage is the JSON
// usage object; extra holds additional root fields, prefixed by a comma.
func UsageChunk(usage, extra string) string {
	return Chunk(`"choices":[],"usage":` + usage + extra)
}

// FinishChunk returns a chunk with an empty delta and the given finish
// reason, and no usage.
func FinishChunk(reason string) string {
	return Chunk(`"choices":[{"index":0,"delta":{},"finish_reason":"` + reason + `"}]`)
}

// Done is the SSE terminator.
const Done = "data: [DONE]\n\n"

// TrailingFinish returns a stream whose usage-only chunk arrives before the
// finish_reason chunk, as NVIDIA NIM sends it. The usage object carries the
// counts behind [WantUsage] plus extraUsage (comma-prefixed object members);
// extraRoot holds additional root fields of the usage chunk.
func TrailingFinish(content, extraUsage, extraRoot string) []string {
	return []string{
		ContentChunk(content),
		UsageChunk(`{"prompt_tokens":17,"completion_tokens":227,"total_tokens":244`+extraUsage+`}`, extraRoot),
		FinishChunk("stop"),
		Done,
	}
}

// Serve starts a server that answers every request with chunks as an SSE
// stream and returns its URL. The server is closed when the test ends.
func Serve(t testing.TB, chunks ...string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			_, _ = w.Write([]byte(c))
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// Prompt is a minimal prompt for stream tests.
var Prompt = fantasy.Prompt{fantasy.NewUserMessage("Hi")}

// Finish streams a call to model, fails on any error part, and returns the
// single finish part.
func Finish(t testing.TB, model fantasy.LanguageModel) fantasy.StreamPart {
	t.Helper()
	stream, err := model.Stream(t.Context(), fantasy.Call{Prompt: Prompt})
	require.NoError(t, err)
	var finishes []fantasy.StreamPart
	for part := range stream {
		require.NotEqual(t, fantasy.StreamPartTypeError, part.Type, "unexpected error: %v", part.Error)
		if part.Type == fantasy.StreamPartTypeFinish {
			finishes = append(finishes, part)
		}
	}
	require.Len(t, finishes, 1)
	return finishes[0]
}
