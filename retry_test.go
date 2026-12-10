package fantasy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestIsRetryableError(t *testing.T) {
	t.Parallel()

	t.Run("RetryableError decides ahead of a wrapped ProviderError", func(t *testing.T) {
		t.Parallel()
		cause := &ProviderError{StatusCode: 400, Message: "bad request"}
		if !isRetryableError(fmt.Errorf("wrapped: %w", selfRetryableError{retry: true, cause: cause})) {
			t.Error("expected a RetryableError reporting true to be retryable")
		}
		if isRetryableError(selfRetryableError{retry: false, cause: &net.OpError{Op: "dial"}}) {
			t.Error("expected a RetryableError reporting false not to be retryable")
		}
	})

	t.Run("retryable ProviderError", func(t *testing.T) {
		t.Parallel()
		err := &ProviderError{
			StatusCode: 429,
			Message:    "rate limited",
		}
		if !isRetryableError(err) {
			t.Error("expected retryable ProviderError to be retryable")
		}
	})

	t.Run("non-retryable ProviderError", func(t *testing.T) {
		t.Parallel()
		err := &ProviderError{
			StatusCode: 400,
			Message:    "bad request",
		}
		if isRetryableError(err) {
			t.Error("expected non-retryable ProviderError to not be retryable")
		}
	})

	t.Run("net.OpError is retryable", func(t *testing.T) {
		t.Parallel()
		err := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
		if !isRetryableError(err) {
			t.Error("expected net.OpError to be retryable")
		}
	})

	t.Run("context.Canceled is not retryable", func(t *testing.T) {
		t.Parallel()
		err := context.Canceled
		if isRetryableError(err) {
			t.Error("expected context.Canceled to not be retryable")
		}
	})

	t.Run("context.DeadlineExceeded is not retryable", func(t *testing.T) {
		t.Parallel()
		err := context.DeadlineExceeded
		if isRetryableError(err) {
			t.Error("expected context.DeadlineExceeded to not be retryable")
		}
	})

	t.Run("generic error is not retryable", func(t *testing.T) {
		t.Parallel()
		err := errors.New("something went wrong")
		if isRetryableError(err) {
			t.Error("expected generic error to not be retryable")
		}
	})

	t.Run("HTTP/2 stream error is retryable", func(t *testing.T) {
		t.Parallel()
		err := errors.New("stream error: stream ID 27; INTERNAL_ERROR; received from peer")
		if !isRetryableError(err) {
			t.Error("expected HTTP/2 stream error to be retryable")
		}
	})

	t.Run("HTTP/2 connection error is retryable", func(t *testing.T) {
		t.Parallel()
		err := errors.New("connection error: INTERNAL_ERROR")
		if !isRetryableError(err) {
			t.Error("expected HTTP/2 connection error to be retryable")
		}
	})

	t.Run("ProviderError wrapping HTTP/2 stream error is retryable", func(t *testing.T) {
		t.Parallel()
		rawErr := errors.New("stream error: stream ID 5; REFUSED_STREAM")
		err := &ProviderError{
			Title:   "stream transport error",
			Message: "REFUSED_STREAM",
			Cause:   rawErr,
		}
		if !isRetryableError(err) {
			t.Error("expected ProviderError wrapping HTTP/2 stream error to be retryable")
		}
	})
}

func TestRetryWithExponentialBackoff_ConnectionErrors(t *testing.T) {
	t.Parallel()

	t.Run("retries on net.OpError", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)

		result, err := retryFn(context.Background(), func() (int, error) {
			attempts++
			if attempts < 3 {
				return 0, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
			}
			return 42, nil
		})
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if result != 42 {
			t.Fatalf("expected result 42, got %d", result)
		}
		if attempts != 3 {
			t.Fatalf("expected 3 attempts, got %d", attempts)
		}
	})

	t.Run("does not retry on context.Canceled", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)

		_, err := retryFn(context.Background(), func() (int, error) {
			attempts++
			return 0, context.Canceled
		})

		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if attempts != 1 {
			t.Fatalf("expected 1 attempt (no retry), got %d", attempts)
		}
	})

	t.Run("returns RetryError when max retries exceeded on connection error", func(t *testing.T) {
		t.Parallel()
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)

		_, err := retryFn(context.Background(), func() (int, error) {
			return 0, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
		})

		if _, ok := errors.AsType[*RetryError](err); !ok {
			t.Fatalf("expected RetryError, got %T: %v", err, err)
		}
	})

	t.Run("retries on HTTP/2 stream error", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)

		result, err := retryFn(context.Background(), func() (int, error) {
			attempts++
			if attempts < 3 {
				return 0, errors.New("stream error: stream ID 27; INTERNAL_ERROR; received from peer")
			}
			return 42, nil
		})
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if result != 42 {
			t.Fatalf("expected result 42, got %d", result)
		}
		if attempts != 3 {
			t.Fatalf("expected 3 attempts, got %d", attempts)
		}
	})
}

func TestRetryWithAuthRefresh(t *testing.T) {
	t.Parallel()

	authErr := func() error { return &ProviderError{StatusCode: 401, Message: "unauthorized"} }

	t.Run("refreshes and retries transparently on a flagged non-401 auth error", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		refreshed := 0
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
			OnAuthRefresh: func(_ context.Context, _ *ProviderError) error {
				refreshed++
				return nil
			},
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)
		result, err := retryFn(context.Background(), func() (int, error) {
			attempts++
			if attempts == 1 {
				// No 401 status; classified as auth purely via the flag,
				// mirroring an expired AWS SSO session.
				return 0, &ProviderError{Message: "failed to refresh cached credentials", AuthError: true}
			}
			return 7, nil
		})
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if result != 7 {
			t.Fatalf("expected result 7, got %d", result)
		}
		if refreshed != 1 {
			t.Fatalf("expected 1 refresh, got %d", refreshed)
		}
		if attempts != 2 {
			t.Fatalf("expected 2 attempts, got %d", attempts)
		}
	})

	t.Run("refreshes and retries transparently on 401", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		refreshed := 0
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
			OnAuthRefresh: func(_ context.Context, _ *ProviderError) error {
				refreshed++
				return nil
			},
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)
		result, err := retryFn(context.Background(), func() (int, error) {
			attempts++
			if attempts == 1 {
				return 0, authErr()
			}
			return 7, nil
		})
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if result != 7 {
			t.Fatalf("expected result 7, got %d", result)
		}
		if refreshed != 1 {
			t.Fatalf("expected 1 refresh, got %d", refreshed)
		}
		if attempts != 2 {
			t.Fatalf("expected 2 attempts, got %d", attempts)
		}
	})

	t.Run("returns original error when refresh fails", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
			OnAuthRefresh: func(_ context.Context, _ *ProviderError) error {
				return errors.New("login canceled")
			},
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)
		_, err := retryFn(context.Background(), func() (int, error) {
			attempts++
			return 0, authErr()
		})

		providerErr, ok := errors.AsType[*ProviderError](err)
		if !ok || providerErr.StatusCode != 401 {
			t.Fatalf("expected original 401 ProviderError, got %T: %v", err, err)
		}
		if attempts != 1 {
			t.Fatalf("expected 1 attempt (no retry after failed refresh), got %d", attempts)
		}
	})

	t.Run("attempts at most one refresh", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		refreshed := 0
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
			OnAuthRefresh: func(_ context.Context, _ *ProviderError) error {
				refreshed++
				return nil
			},
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)
		_, err := retryFn(context.Background(), func() (int, error) {
			attempts++
			return 0, authErr()
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if refreshed != 1 {
			t.Fatalf("expected exactly 1 refresh, got %d", refreshed)
		}
		// 1 initial + 1 retry after refresh = 2 attempts.
		if attempts != 2 {
			t.Fatalf("expected 2 attempts, got %d", attempts)
		}
	})

	t.Run("does not refresh on non-auth errors", func(t *testing.T) {
		t.Parallel()
		refreshed := 0
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
			OnAuthRefresh: func(_ context.Context, _ *ProviderError) error {
				refreshed++
				return nil
			},
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)
		_, _ = retryFn(context.Background(), func() (int, error) {
			return 0, &ProviderError{StatusCode: 429, Message: "rate limited"}
		})
		if refreshed != 0 {
			t.Fatalf("expected no refresh on 429, got %d", refreshed)
		}
	})

	t.Run("auth retry does not consume general retry budget", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		opts := RetryOptions{
			MaxRetries:     2,
			InitialDelayIn: 1 * time.Millisecond,
			BackoffFactor:  2.0,
			OnAuthRefresh: func(_ context.Context, _ *ProviderError) error {
				return nil
			},
		}

		retryFn := RetryWithExponentialBackoffRespectingRetryHeaders[int](opts)
		result, err := retryFn(context.Background(), func() (int, error) {
			attempts++
			switch attempts {
			case 1:
				return 0, authErr() // resolved via refresh, not the retry budget
			case 2, 3:
				return 0, &ProviderError{StatusCode: 500, Message: "server error"}
			default:
				return 99, nil
			}
		})
		if err != nil {
			t.Fatalf("expected success after auth refresh + 2 transport retries, got %v", err)
		}
		if result != 99 {
			t.Fatalf("expected result 99, got %d", result)
		}
		if attempts != 4 {
			t.Fatalf("expected 4 attempts, got %d", attempts)
		}
	})
}

func TestIsAuthError(t *testing.T) {
	t.Parallel()

	if !isAuthError(&ProviderError{StatusCode: 401}) {
		t.Error("expected 401 to be an auth error")
	}
	if isAuthError(&ProviderError{StatusCode: 403}) {
		t.Error("expected 403 to not be an auth error")
	}
	if isAuthError(&ProviderError{StatusCode: 500}) {
		t.Error("expected 500 to not be an auth error")
	}
	if !isAuthError(&ProviderError{AuthError: true}) {
		t.Error("expected an AuthError-flagged error to be an auth error")
	}
}

func TestGetRetryDelayInMs(t *testing.T) {
	t.Parallel()
	const backoff = 5 * time.Second
	for _, tt := range []struct {
		name    string
		headers map[string]string
		want    time.Duration
	}{
		{"fractional seconds", map[string]string{"retry-after": "1.5"}, 1500 * time.Millisecond},
		{"subsecond delay", map[string]string{"retry-after": "0.5"}, 500 * time.Millisecond},
		{"fractional milliseconds", map[string]string{"retry-after-ms": "1.5"}, 1500 * time.Microsecond},
		{"submillisecond delay", map[string]string{"retry-after-ms": "0.5"}, 500 * time.Microsecond},
		{"milliseconds take precedence", map[string]string{"retry-after-ms": "0.5", "retry-after": "2"}, 500 * time.Microsecond},
		{"integer seconds", map[string]string{"retry-after": "2"}, 2 * time.Second},
		{"integer milliseconds", map[string]string{"retry-after-ms": "250"}, 250 * time.Millisecond},
		{"invalid milliseconds fall back to seconds", map[string]string{"retry-after-ms": "invalid", "retry-after": "1.5"}, 1500 * time.Millisecond},
		{"missing headers", nil, backoff},
		{"invalid delay", map[string]string{"retry-after": "invalid"}, backoff},
		{"zero delay", map[string]string{"retry-after": "0"}, backoff},
		{"negative delay", map[string]string{"retry-after": "-1"}, backoff},
		{"excessive delay", map[string]string{"retry-after": "60"}, backoff},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := &ProviderError{StatusCode: 429, ResponseHeaders: tt.headers}
			if got := getRetryDelayInMs(err, backoff, 60*time.Second); got != tt.want {
				t.Errorf("getRetryDelayInMs() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRetryWithExponentialBackoff_FractionalRetryHeader(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var delay time.Duration
	attempts := 0
	retry := RetryWithExponentialBackoffRespectingRetryHeaders[int](RetryOptions{
		MaxRetries:     1,
		InitialDelayIn: 5 * time.Second,
		BackoffFactor:  2,
		OnRetry: func(_ *ProviderError, d time.Duration) {
			delay = d
			cancel() // Observe the selected delay without sleeping or making another request.
		},
	})
	_, err := retry(ctx, func() (int, error) {
		attempts++
		return 0, &ProviderError{StatusCode: 429, ResponseHeaders: map[string]string{"retry-after": "1.5"}}
	})
	if delay != 1500*time.Millisecond {
		t.Errorf("retry delay = %v, want 1.5s", delay)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
}

type selfRetryableError struct {
	retry bool
	cause error
}

func (e selfRetryableError) Error() string     { return "self-classified" }
func (e selfRetryableError) Unwrap() error     { return e.cause }
func (e selfRetryableError) IsRetryable() bool { return e.retry }

func TestRetryDeadline(t *testing.T) {
	t.Parallel()

	quotaBody := `{"error":"You've exceeded your subscription rate limits. Upgrade, or try again later."}`

	t.Run("quota exhaustion without a deadline is not retried", func(t *testing.T) {
		t.Parallel()

		attempts := 0
		retry := RetryWithExponentialBackoffRespectingRetryHeaders[int](RetryOptions{
			MaxRetries:     3,
			InitialDelayIn: time.Millisecond,
			BackoffFactor:  2,
		})

		_, err := retry(context.Background(), func() (int, error) {
			attempts++
			return 0, &ProviderError{
				StatusCode:     http.StatusTooManyRequests,
				Title:          "too many requests",
				Message:        quotaBody,
				QuotaExhausted: true,
			}
		})

		if attempts != 1 {
			t.Errorf("attempts = %d, want 1: no retry can succeed without a renewal deadline", attempts)
		}
		if _, ok := errors.AsType[*ProviderError](err); !ok {
			t.Fatalf("error = %v, want the original *ProviderError unwrapped", err)
		}
	})

	t.Run("quota exhaustion renewing beyond the budget fails fast", func(t *testing.T) {
		t.Parallel()

		attempts := 0
		retry := RetryWithExponentialBackoffRespectingRetryHeaders[int](RetryOptions{
			MaxRetries:     3,
			InitialDelayIn: time.Millisecond,
			BackoffFactor:  2,
			MaxRetryDelay:  time.Second,
		})

		quotaErr := &ProviderError{
			StatusCode:     http.StatusTooManyRequests,
			Title:          "too many requests",
			Message:        quotaBody,
			QuotaExhausted: true,
			RetryAt:        time.Now().Add(time.Hour),
		}

		_, err := retry(context.Background(), func() (int, error) {
			attempts++
			return 0, quotaErr
		})

		if attempts != 1 {
			t.Errorf("attempts = %d, want 1: renewal lies beyond the retry budget", attempts)
		}
		if err != error(quotaErr) {
			t.Fatalf("error = %v, want the original quota error naming the renewal moment", err)
		}
		if !strings.Contains(err.Error(), "retry at ") {
			t.Errorf("error %q does not name the retry deadline", err.Error())
		}
	})

	t.Run("retry deadline within the budget is waited out", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var delay time.Duration
		attempts := 0
		retry := RetryWithExponentialBackoffRespectingRetryHeaders[int](RetryOptions{
			MaxRetries:     1,
			InitialDelayIn: 5 * time.Second,
			BackoffFactor:  2,
			MaxRetryDelay:  time.Minute,
			OnRetry: func(_ *ProviderError, d time.Duration) {
				delay = d
				cancel() // Observe the selected delay without sleeping or making another request.
			},
		})

		_, err := retry(ctx, func() (int, error) {
			attempts++
			return 0, &ProviderError{
				StatusCode:     http.StatusTooManyRequests,
				RetryAt:        time.Now().Add(30 * time.Second),
				QuotaExhausted: true,
			}
		})

		if attempts != 1 {
			t.Fatalf("attempts = %d, want 1", attempts)
		}
		if delay <= 25*time.Second || delay > 30*time.Second {
			t.Errorf("retry delay = %v, want roughly the 30s until the deadline", delay)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	})

	t.Run("header deadline beyond the budget falls back to backoff", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var delay time.Duration
		retry := RetryWithExponentialBackoffRespectingRetryHeaders[int](RetryOptions{
			MaxRetries:     1,
			InitialDelayIn: 5 * time.Second,
			BackoffFactor:  2,
			OnRetry: func(_ *ProviderError, d time.Duration) {
				delay = d
				cancel()
			},
		})

		_, err := retry(ctx, func() (int, error) {
			return 0, &ProviderError{
				StatusCode:      http.StatusTooManyRequests,
				ResponseHeaders: map[string]string{"retry-after": "3600"},
				RetryAt:         time.Now().Add(time.Hour),
			}
		})

		if delay != 5*time.Second {
			t.Errorf("retry delay = %v, want the 5s backoff: a non-quota hint beyond the budget keeps previous behavior", delay)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	})
}
