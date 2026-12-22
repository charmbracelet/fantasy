package wire

import "charm.land/fantasy/v2"

// PublicMessage is the message of fe that a server codec may send to its own
// client, or "" when that client must get a generic one; kind is the kind
// the whole error chain is reported as. Only kinds about the client's own
// request keep the provider's text, since it says how to fix the request.
// Any other kind describes the gateway's account or upstream (an AWS ARN, a
// project or organization id, a proxy's HTML page quoted by NotJSON), and
// that must not reach an untrusted client. New kinds are redacted until they
// are listed here.
//
//go:noinline // not hot; inlined copies cost binary size
func PublicMessage(kind fantasy.ErrorKind, fe *fantasy.Error) string {
	if fe == nil || !requestShaped(kind) || !requestShaped(fe.Kind) {
		return "" // fe may be a wrapper of another kind than the chain's
	}
	return fe.Message
}

func requestShaped(kind fantasy.ErrorKind) bool {
	switch kind {
	case fantasy.ErrInvalidRequest, fantasy.ErrContextOverflow, fantasy.ErrContentFilter,
		fantasy.ErrReasoningRejected, fantasy.ErrRateLimit:
		return true
	}
	return false
}
