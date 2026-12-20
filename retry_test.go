package fantasy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A single attempt returns the error bare: no RetryError, no behavior
// change for callers that do not retry.
func TestRetryErrorSingleAttempt(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    RetryPolicy
		err  error
	}{
		{"non-retryable", fast, errors.New("plain")},
		{"attempts cap 1", RetryPolicy{Attempts: 1, Delay: time.Millisecond}, &Error{Kind: ErrOverloaded, API: "x"}},
		{"hook declines", RetryPolicy{Attempts: 3, Delay: time.Millisecond, OnRetry: func(context.Context, Retry) *Request { return nil }}, &Error{Kind: ErrRateLimit, API: "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &script{attempts: [][]step{{fail(tc.err)}, finishSteps()}}
			_, err := drain(WithRetry(tc.p)(s), t.Context(), &Request{})
			if s.calls() != 1 {
				t.Fatalf("%d calls, want 1", s.calls())
			}
			if err != tc.err {
				t.Fatalf("got %T %v, want the bare error", err, err)
			}
			var re *RetryError
			if errors.As(err, &re) {
				t.Fatalf("single attempt wrapped in %+v", re)
			}
		})
	}
}

// After retries the last error is wrapped in *RetryError, which Unwrap
// exposes so errors.Is/As and KindOf still reach the *fantasy.Error.
func TestRetryErrorAfterRetries(t *testing.T) {
	last := &Error{Kind: ErrRateLimit, API: "x", Status: 429, Message: "last", RetryAfter: 2 * time.Second, Cause: context.DeadlineExceeded}
	s := &script{attempts: [][]step{{kindErr(ErrOverloaded)}, {kindErr(ErrTransient)}, {fail(last)}}}
	p := RetryPolicy{Attempts: 3, Delay: time.Millisecond, MaxDelay: time.Second}
	_, err := drain(WithRetry(p)(s), t.Context(), &Request{})
	if s.calls() != 3 {
		t.Fatalf("%d calls, want 3", s.calls())
	}
	var re *RetryError
	if !errors.As(err, &re) {
		t.Fatalf("got %T %v, want *RetryError", err, err)
	}
	if re.Attempts != 3 || re.Err != last || re.Unwrap() != last {
		t.Fatalf("RetryError %+v, Unwrap %v", re, re.Unwrap())
	}
	if !strings.Contains(err.Error(), "failed after 3 attempts") || !strings.Contains(err.Error(), "last") {
		t.Fatalf("message %q", err.Error())
	}
	if !errors.Is(err, last) || !errors.Is(err, ErrRateLimit) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("errors.Is through RetryError: %v", err)
	}
	if KindOf(err) != ErrRateLimit {
		t.Fatalf("KindOf %v", KindOf(err))
	}
	fe, ok := errors.AsType[*Error](err)
	if !ok || fe != last || fe.Status != 429 || fe.RetryAfter != 2*time.Second {
		t.Fatalf("errors.As *Error: %+v", fe)
	}
	// A retry hook stopping after a repair still wraps when a call was
	// retried, and reports the attempts made.
	s = &script{attempts: [][]step{{kindErr(ErrOverloaded)}, {kindErr(ErrOverloaded)}, finishSteps()}}
	p = fast
	p.Attempts = 5
	p.OnRetry = func(_ context.Context, r Retry) *Request {
		if r.Attempt == 1 {
			return r.Request
		}
		return nil
	}
	_, err = drain(WithRetry(p)(s), t.Context(), &Request{})
	var re2 *RetryError
	if s.calls() != 2 || !errors.As(err, &re2) || re2.Attempts != 2 || KindOf(re2.Err) != ErrOverloaded {
		t.Fatalf("%d calls, err %v", s.calls(), err)
	}
}

func TestRetryErrorNilErr(t *testing.T) {
	if got := (&RetryError{Attempts: 2}).Error(); got != "failed after 2 attempts" {
		t.Fatalf("got %q", got)
	}
	if (&RetryError{Attempts: 2}).Unwrap() != nil {
		t.Fatal("nil Err should unwrap to nil")
	}
}
