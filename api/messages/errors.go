package messages

import (
	"cmp"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/transport"
)

// errorKind refines kind using the error type and message in an Anthropic
// error body. Status-only classification stays when the type is unknown.
func errorKind(kind fantasy.ErrorKind, typ, msg string) fantasy.ErrorKind {
	switch typ {
	case "overloaded_error":
		return fantasy.ErrOverloaded
	case "rate_limit_error":
		return fantasy.ErrRateLimit
	case "authentication_error", "permission_error":
		return fantasy.ErrAuth
	case "not_found_error":
		return fantasy.ErrNotFound
	case "request_too_large":
		// 413: the request body exceeds the 32 MB limit, not the context
		// window. It stays ErrContextOverflow: either way the caller must
		// shrink the request, which is what that kind tells it to do.
		return fantasy.ErrContextOverflow
	case "billing_error":
		return fantasy.ErrQuota
	case "api_error", "timeout_error":
		return fantasy.ErrTransient
	case "invalid_request_error":
		m := strings.ToLower(msg)
		switch {
		case strings.Contains(m, "prompt is too long"),
			strings.Contains(m, "exceed context limit"):
			return fantasy.ErrContextOverflow
		// Same test as Crush's thinking_replay.go: a replayed thinking block
		// whose signature no longer verifies, or that was edited.
		case strings.Contains(m, "thinking") &&
			(strings.Contains(m, "signature") || strings.Contains(m, "cannot be modified")):
			return fantasy.ErrReasoningRejected
		}
		return fantasy.ErrInvalidRequest
	}
	return kind
}

// statusError classifies a non-2xx response with Anthropic's error body.
func statusError(se *transport.StatusError) *fantasy.Error {
	body := parseError(se.Body)
	fe := se.Classify(API, body.Error.Type, body.Error.Message)
	fe.Kind = errorKind(fe.Kind, body.Error.Type, body.Error.Message)
	if fe.RequestID == "" {
		fe.RequestID = body.RequestID
	}
	return fe
}

// streamError is an error event received mid-stream, after a 2xx status.
// A type this package does not know stays ErrUnknown.
func streamError(d *ErrorDetail) *fantasy.Error {
	return &fantasy.Error{
		Kind:    errorKind(fantasy.ErrUnknown, d.Type, d.Message),
		API:     API,
		Code:    d.Type,
		Message: cmp.Or(d.Message, streamErrorMessage),
	}
}

// streamErrorMessage is the message of an in-stream error that has none.
const streamErrorMessage = "error in stream"

// invalid reports a request the API cannot express; the server codecs
// call it too.
func invalid(param, msg string) *fantasy.Error { return wire.Invalid(API, param, msg) }
