package wire

import (
	"errors"
	"fmt"
	"testing"

	"charm.land/fantasy/v2"
)

// TestErrorWrapperTypedNil: a typed nil *fantasy.Error first in a joined
// chain does not hide a real one behind it; errors.AsType alone stops at
// the nil pointer, so the api packages' HTTPError classified such a result
// as the default error instead of the adapter's.
func TestErrorWrapperTypedNil(t *testing.T) {
	quota := &fantasy.Error{Kind: fantasy.ErrQuota, API: "test"}
	boom := errors.New("boom")
	for _, tc := range []struct {
		name  string
		err   error
		found bool // whether the quota error must be found in the result
	}{
		{"real", quota, true},
		{"wrapped real", fmt.Errorf("a: %w", quota), true},
		{"typed nil", (*fantasy.Error)(nil), false},
		{"wrapped typed nil", fmt.Errorf("a: %w", (*fantasy.Error)(nil)), false},
		{"join typed nil then real", errors.Join((*fantasy.Error)(nil), quota), true},
		{"join typed nil then wrapper", errors.Join((*fantasy.Error)(nil), fmt.Errorf("b: %w", quota)), true},
		{"join other then typed nil", errors.Join(boom, (*fantasy.Error)(nil)), false},
		{"wrap join with typed nil first", fmt.Errorf("a: %w", errors.Join((*fantasy.Error)(nil), quota)), true},
		{"join typed nil then other", errors.Join((*fantasy.Error)(nil), boom), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := errorWrapper(tc.err)
			if !tc.found {
				if got != nil {
					t.Fatalf("errorWrapper = %v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("errorWrapper = nil, want the error carrying quota")
			}
			fe, ok := errors.AsType[*fantasy.Error](got)
			if !ok || fe != quota {
				t.Fatalf("errorWrapper = %v (%T), want the wrapper of quota", got, got)
			}
		})
	}
}
