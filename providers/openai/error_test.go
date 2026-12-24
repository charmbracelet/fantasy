package openai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"charm.land/fantasy"
	"github.com/charmbracelet/openai-go/packages/ssestream"
	"github.com/stretchr/testify/require"
)

func TestToProviderErr_WrapsUnexpectedEOF(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
	}{
		{"direct", io.ErrUnexpectedEOF},
		{"wrapped", fmt.Errorf("read stream: %w", io.ErrUnexpectedEOF)},
		{"double_wrapped", fmt.Errorf("openai: %w", fmt.Errorf("sse: %w", io.ErrUnexpectedEOF))},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := toProviderErr(tc.err)

			providerErr, ok := errors.AsType[*fantasy.ProviderError](got)
			if !ok {
				t.Fatalf("toProviderErr did not wrap %v as *fantasy.ProviderError (got %T)", tc.err, got)
			}
			if !errors.Is(providerErr.Cause, io.ErrUnexpectedEOF) {
				t.Errorf("ProviderError.Cause = %v, want chain containing io.ErrUnexpectedEOF", providerErr.Cause)
			}
			if !providerErr.IsRetryable() {
				t.Error("wrapped io.ErrUnexpectedEOF must be retryable so retry.go engages")
			}
		})
	}
}

func TestToProviderErr_PassesThroughUnrelatedErrors(t *testing.T) {
	t.Parallel()

	err := errors.New("something unrelated")
	got := toProviderErr(err)
	if got != err {
		t.Errorf("toProviderErr mutated unrelated error: got %v, want %v", got, err)
	}
}

func TestToProviderErr_PassesThroughPlainEOF(t *testing.T) {
	t.Parallel()

	got := toProviderErr(io.EOF)
	if _, ok := errors.AsType[*fantasy.ProviderError](got); ok {
		t.Errorf("toProviderErr wrapped io.EOF as ProviderError; should pass through")
	}
}

// A mid-stream in-band SSE error event must be classified as retryable when
// it reports a transient server_error, otherwise it skips retry.go entirely.
func TestToProviderErr_StreamErrorServerErrorIsRetryable(t *testing.T) {
	t.Parallel()

	streamErr := &ssestream.StreamError{
		Message: `received error while streaming: {"message":"Streaming response failed","type":"server_error","param":null,"code":"server_error"}`,
		Event: ssestream.Event{
			Data: []byte(`{"error":{"message":"Streaming response failed","type":"server_error","param":null,"code":"server_error"}}`),
		},
	}

	got := toProviderErr(streamErr)

	providerErr, ok := errors.AsType[*fantasy.ProviderError](got)
	if !ok {
		t.Fatalf("toProviderErr did not wrap StreamError as *fantasy.ProviderError (got %T)", got)
	}
	if !providerErr.IsRetryable() {
		t.Error("server_error stream failure must be retryable so retry.go engages")
	}
	if !providerErr.TransientError {
		t.Error("TransientError must be set for a transient stream error")
	}
	if providerErr.StatusCode != 0 {
		t.Errorf("StatusCode = %d, want 0 (no HTTP status was returned)", providerErr.StatusCode)
	}
	if providerErr.Message != "Streaming response failed" {
		t.Errorf("Message = %q, want the parsed error body message", providerErr.Message)
	}
	if !errors.Is(providerErr.Cause, streamErr) {
		t.Errorf("Cause chain must include the original *ssestream.StreamError")
	}
}

func TestToProviderErr_StreamErrorTransientTypes(t *testing.T) {
	t.Parallel()

	for _, errType := range []string{"server_error", "internal_error", "overloaded_error", "api_error", "rate_limit_error"} {
		t.Run(errType, func(t *testing.T) {
			t.Parallel()

			streamErr := &ssestream.StreamError{
				Message: "received error while streaming: ...",
				Event: ssestream.Event{
					Data: []byte(`{"error":{"message":"transient","type":"` + errType + `"}}`),
				},
			}

			got := toProviderErr(streamErr)

			providerErr, ok := errors.AsType[*fantasy.ProviderError](got)
			if !ok {
				t.Fatalf("toProviderErr did not wrap StreamError (got %T)", got)
			}
			if !providerErr.IsRetryable() {
				t.Errorf("%s stream failure must be retryable", errType)
			}
		})
	}
}

func TestToProviderErr_StreamErrorUnknownTypeIsNotRetryable(t *testing.T) {
	t.Parallel()

	streamErr := &ssestream.StreamError{
		Message: `received error while streaming: {"message":"bad request","type":"invalid_request_error","param":null,"code":"invalid_request_error"}`,
		Event: ssestream.Event{
			Data: []byte(`{"error":{"message":"bad request","type":"invalid_request_error","param":null,"code":"invalid_request_error"}}`),
		},
	}

	got := toProviderErr(streamErr)

	providerErr, ok := errors.AsType[*fantasy.ProviderError](got)
	if !ok {
		t.Fatalf("toProviderErr did not wrap StreamError as *fantasy.ProviderError (got %T)", got)
	}
	if providerErr.IsRetryable() {
		t.Error("a non-transient stream error type must not be retryable")
	}
}

func TestToProviderErr_StreamErrorMalformedBodyFallsBackToRawMessage(t *testing.T) {
	t.Parallel()

	streamErr := &ssestream.StreamError{
		Message: "received error while streaming: not json",
		Event:   ssestream.Event{Data: []byte("not json")},
	}

	got := toProviderErr(streamErr)

	providerErr, ok := errors.AsType[*fantasy.ProviderError](got)
	if !ok {
		t.Fatalf("toProviderErr did not wrap StreamError as *fantasy.ProviderError (got %T)", got)
	}
	if providerErr.Message != streamErr.Message {
		t.Errorf("Message = %q, want fallback to raw StreamError.Message %q", providerErr.Message, streamErr.Message)
	}
	if providerErr.IsRetryable() {
		t.Error("unparseable stream error body must not be assumed retryable")
	}
}

// ErrorType carries the provider's own name for the failure on both paths an
// OpenAI error can take, so a caller does not have to tell them apart.
func TestToProviderErr_CarriesTheErrorType(t *testing.T) {
	t.Parallel()

	t.Run("stream error event", func(t *testing.T) {
		t.Parallel()

		streamErr := &ssestream.StreamError{
			Event: ssestream.Event{
				Type: "error",
				Data: []byte(`{"error":{"message":"Overloaded","type":"server_error"}}`),
			},
		}

		providerErr, ok := errors.AsType[*fantasy.ProviderError](toProviderErr(streamErr))
		if !ok {
			t.Fatalf("toProviderErr did not wrap %v as *fantasy.ProviderError", streamErr)
		}
		if providerErr.ErrorType != "server_error" {
			t.Errorf("ErrorType = %q, want %q", providerErr.ErrorType, "server_error")
		}
	})

	// code stands in when the payload names no type: OpenAI puts the useful
	// word in whichever it feels like, e.g. type "tokens" alongside code
	// "rate_limit_exceeded".
	t.Run("code stands in for a missing type", func(t *testing.T) {
		t.Parallel()

		streamErr := &ssestream.StreamError{
			Event: ssestream.Event{
				Type: "error",
				Data: []byte(`{"error":{"message":"Rate limited","code":"rate_limit_exceeded"}}`),
			},
		}

		providerErr, ok := errors.AsType[*fantasy.ProviderError](toProviderErr(streamErr))
		if !ok {
			t.Fatalf("toProviderErr did not wrap %v as *fantasy.ProviderError", streamErr)
		}
		if providerErr.ErrorType != "rate_limit_exceeded" {
			t.Errorf("ErrorType = %q, want %q", providerErr.ErrorType, "rate_limit_exceeded")
		}
	})

	// The other path an OpenAI error takes: a rejected request rather than a
	// failing stream. A real round trip is what builds the SDK error here,
	// since it reads the type off fields only the transport fills in.
	t.Run("rejected request", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"Rate limit reached","type":"tokens","code":"rate_limit_exceeded"}}`))
		}))
		defer server.Close()

		provider, err := New(WithAPIKey("test-api-key"), WithBaseURL(server.URL))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		model, err := provider.LanguageModel(context.Background(), "gpt-4")
		if err != nil {
			t.Fatalf("LanguageModel: %v", err)
		}
		_, err = model.Generate(context.Background(), fantasy.Call{Prompt: testPrompt})
		if err == nil {
			t.Fatal("the request was meant to be rejected")
		}

		providerErr, ok := errors.AsType[*fantasy.ProviderError](err)
		if !ok {
			t.Fatalf("error is %T, want *fantasy.ProviderError", err)
		}
		if providerErr.ErrorType != "tokens" {
			t.Errorf("ErrorType = %q, want %q", providerErr.ErrorType, "tokens")
		}
	})
}

func TestToProviderErr_CarriesTheRequestID(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "req_openai123")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"Invalid model","type":"invalid_request_error"}}`))
	}))
	defer server.Close()

	provider, err := New(WithAPIKey("test-api-key"), WithBaseURL(server.URL))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	model, err := provider.LanguageModel(context.Background(), "gpt-4")
	if err != nil {
		t.Fatalf("LanguageModel: %v", err)
	}
	_, err = model.Generate(context.Background(), fantasy.Call{Prompt: testPrompt})

	providerErr, ok := errors.AsType[*fantasy.ProviderError](err)
	if !ok {
		t.Fatalf("error is %T, want *fantasy.ProviderError", err)
	}
	if providerErr.RequestID != "req_openai123" {
		t.Errorf("RequestID = %q, want %q", providerErr.RequestID, "req_openai123")
	}
}

func TestToHeaderMap_PreservesLowercasedKeys(t *testing.T) {
	t.Parallel()

	for i := 0; i < 200; i++ {
		h := http.Header{
			"Retry-After":     []string{"10"},
			"Retry-After-Ms":  []string{"1500"},
			"X-Custom-Header": []string{"foo"},
		}
		got := toHeaderMap(h)
		if got["retry-after"] != "10" {
			t.Fatalf("iteration %d: got retry-after %q, want %q", i, got["retry-after"], "10")
		}
		if got["retry-after-ms"] != "1500" {
			t.Fatalf("iteration %d: got retry-after-ms %q, want %q", i, got["retry-after-ms"], "1500")
		}
		if got["x-custom-header"] != "foo" {
			t.Fatalf("iteration %d: got x-custom-header %q, want %q", i, got["x-custom-header"], "foo")
		}
		if got["Retry-After"] != "10" {
			t.Fatalf("iteration %d: got Retry-After %q, want %q", i, got["Retry-After"], "10")
		}
	}
}

// Some OpenAI-compatible servers and gateways word the overflow in their own
// way and rely on the standard error code to name it.
func TestToProviderErr_ContextLengthExceededCode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want bool
	}{
		{
			name: "code with a message no pattern matches",
			body: `{"error":{"message":"Your input exceeds the context window of this model.","type":"invalid_request_error","param":"input","code":"context_length_exceeded"}}`,
			want: true,
		},
		{
			name: "code without a type",
			body: `{"error":{"message":"Request rejected.","code":"context_length_exceeded"}}`,
			want: true,
		},
		{
			name: "another code",
			body: `{"error":{"message":"Invalid value for temperature.","type":"invalid_request_error","param":"temperature","code":"invalid_value"}}`,
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			provider, err := New(WithAPIKey("test-api-key"), WithBaseURL(server.URL))
			require.NoError(t, err)
			model, err := provider.LanguageModel(t.Context(), "gpt-4o")
			require.NoError(t, err)

			_, err = model.Generate(t.Context(), fantasy.Call{Prompt: testPrompt})

			var providerErr *fantasy.ProviderError
			require.ErrorAs(t, err, &providerErr)
			require.Equal(t, http.StatusBadRequest, providerErr.StatusCode)
			require.Equal(t, tt.want, providerErr.IsContextTooLarge())
			require.False(t, providerErr.IsRetryable())
		})

		t.Run(tt.name+" in a stream event", func(t *testing.T) {
			t.Parallel()

			err := toProviderErr(&ssestream.StreamError{
				Message: "received error while streaming: ...",
				Event:   ssestream.Event{Data: []byte(tt.body)},
			})

			var providerErr *fantasy.ProviderError
			require.ErrorAs(t, err, &providerErr)
			require.Equal(t, tt.want, providerErr.IsContextTooLarge())
			require.False(t, providerErr.IsRetryable())
		})
	}
}
