package fantasy

import (
	"errors"
	"fmt"
	"testing"
)

// TestTypedNilError: a nil *Error held in an error interface is no error: it
// panics nothing and hides no real error beside it.
func TestTypedNilError(t *testing.T) {
	var none *Error
	quota := &Error{Kind: ErrQuota, Message: "out"}
	for _, tc := range []struct {
		name string
		err  error
		want ErrorKind
	}{
		{"alone", none, ErrUnknown},
		{"wrapped", fmt.Errorf("a: %w", none), ErrUnknown},
		{"as a cause", &Error{Cause: none}, ErrUnknown},
		{"joined first", errors.Join(none, quota), ErrQuota},
		{"joined last", errors.Join(quota, none), ErrQuota},
		{"joined deep", fmt.Errorf("a: %w", errors.Join(none, fmt.Errorf("b: %w", quota))), ErrQuota},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := KindOf(tc.err); got != tc.want {
				t.Errorf("KindOf = %v, want %v", got, tc.want)
			}
			if tc.err.Error() == "" {
				t.Error("no text")
			}
			if got := errors.Is(tc.err, ErrQuota); got != (tc.want == ErrQuota) {
				t.Errorf("errors.Is(ErrQuota) = %v", got)
			}
			if fe, ok := kindError(tc.err); ok && fe == nil {
				t.Error("kindError returned a nil *Error")
			}
		})
	}
	if none.Unwrap() != nil || none.Is(ErrUnknown) || none.Retryable() {
		t.Error("a nil *Error has a cause, a kind or a retry")
	}
}
