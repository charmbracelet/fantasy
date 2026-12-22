package wire

import (
	"errors"

	"charm.land/fantasy/v2"
)

// OuterError is the outermost *fantasy.Error in err's tree, or nil. Unlike
// errors.As it looks past a typed nil one, which would hide a real error
// joined behind it.
func OuterError(err error) *fantasy.Error {
	fe, _ := errors.AsType[*fantasy.Error](errorWrapper(err))
	return fe
}

// Public reports whether a server codec may send what fe says (its Message,
// Code and Param) to its own client; kind is the kind the whole error chain
// is reported as. Only kinds about the client's own request qualify, since
// their text says how to fix the request. Any other kind describes the
// gateway's account or upstream (an AWS ARN, the project or organization id
// a rate limit names, a proxy's HTML page quoted by NotJSON), and that must
// not reach an untrusted client. New kinds are redacted until they are
// listed in requestShaped.
//
//go:noinline // not hot; inlined copies cost binary size
func Public(kind fantasy.ErrorKind, fe *fantasy.Error) bool {
	// fe may be a wrapper of another kind than the chain's.
	return fe != nil && requestShaped(kind) && requestShaped(fe.Kind)
}

// PublicMessage is the message of fe that a server codec may send to its own
// client, or "" when that client must get a generic one; kind is the kind
// the whole error chain is reported as (see Public).
//
//go:noinline // not hot; inlined copies cost binary size
func PublicMessage(kind fantasy.ErrorKind, fe *fantasy.Error) string {
	if !Public(kind, fe) {
		return ""
	}
	return fe.Message
}

func requestShaped(kind fantasy.ErrorKind) bool {
	switch kind {
	case fantasy.ErrInvalidRequest, fantasy.ErrContextOverflow, fantasy.ErrContentFilter,
		fantasy.ErrReasoningRejected:
		return true
	}
	return false
}
