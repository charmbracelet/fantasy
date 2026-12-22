package wire

import (
	"testing"

	"charm.land/fantasy/v2"
)

// TestPublicMessage: only an error about the client's own request keeps the
// provider's text.
func TestPublicMessage(t *testing.T) {
	const secret = "arn:aws:iam::123456789012:role/gateway is not authorized"
	keep := map[fantasy.ErrorKind]bool{
		fantasy.ErrInvalidRequest: true, fantasy.ErrContextOverflow: true, fantasy.ErrContentFilter: true,
		fantasy.ErrReasoningRejected: true, fantasy.ErrRateLimit: true,
	}
	// One past the last kind stands for a kind added later.
	for kind := fantasy.ErrUnknown; kind <= fantasy.ErrCanceled+1; kind++ {
		want := ""
		if keep[kind] {
			want = secret
		}
		if got := PublicMessage(kind, &fantasy.Error{Kind: kind, Message: secret}); got != want {
			t.Errorf("%v (%d): %q, want %q", kind, kind, got, want)
		}
	}
	// A wrapper of no known kind is reported as the kind it wraps, but its
	// message is still its own.
	if got := PublicMessage(fantasy.ErrInvalidRequest, &fantasy.Error{Message: secret}); got != "" {
		t.Errorf("message of an unknown wrapper: %q", got)
	}
	if got := PublicMessage(fantasy.ErrInvalidRequest, nil); got != "" {
		t.Errorf("no error: %q", got)
	}
	if got := PublicMessage(fantasy.ErrUnknown, NotJSON("x", "<html>10.0.0.1</html>")); got != "" {
		t.Errorf("a proxy's page: %q", got)
	}
}
