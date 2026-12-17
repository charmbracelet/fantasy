package messages

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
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

// statusError turns a non-2xx response into a *fantasy.Error.
func statusError(err error) error {
	se, ok := errors.AsType[*transport.StatusError](err)
	if !ok {
		return transport.NetError(API, err)
	}
	var body ErrorResponse
	_ = json.Unmarshal(se.Body, &body) // a foreign body (proxy HTML) leaves it empty
	fe := se.Classify(API, body.Error.Type, body.Error.Message, nil)
	fe.Kind = errorKind(fe.Kind, body.Error.Type, body.Error.Message)
	if fe.RequestID == "" {
		fe.RequestID = body.RequestID
	}
	return fe
}

// streamError is an error event received mid-stream, after a 2xx status.
func streamError(d *ErrorDetail, resp *http.Response) *fantasy.Error {
	fe := &fantasy.Error{
		Kind:    errorKind(fantasy.ErrUnknown, d.Type, d.Message),
		API:     API,
		Code:    d.Type,
		Message: d.Message,
	}
	if resp != nil {
		fe.RequestID = resp.Header.Get("Request-Id")
		fe.Header = resp.Header
	}
	if fe.Message == "" {
		fe.Message = "stream error"
	}
	return fe
}

func invalid(param, msg string) *fantasy.Error {
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Param: param, Message: msg}
}
