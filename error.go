package fantasy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// ErrorKind classifies a failure so callers can decide what to do
// without matching strings. It is an error itself, so a kind works as a
// sentinel: errors.Is(err, fantasy.ErrRateLimit) reports whether err
// wraps an *Error of that kind. KindOf also maps bare context errors to
// ErrCanceled, which errors.Is with ErrCanceled does not.
type ErrorKind uint8

const (
	ErrUnknown           ErrorKind = iota
	ErrAuth                        // bad or missing credentials, or forbidden
	ErrRateLimit                   // slow down; RetryAfter may say how long
	ErrQuota                       // out of credit or quota; retrying won't help
	ErrOverloaded                  // the API is overloaded or unavailable
	ErrTransient                   // network failure, reset, timeout or 5xx
	ErrContextOverflow             // the prompt is too long for the model
	ErrInvalidRequest              // the API rejected the request; see Param
	ErrNotFound                    // unknown model or endpoint
	ErrContentFilter               // blocked by a safety filter
	ErrReasoningRejected           // replayed reasoning was not accepted
	ErrCanceled                    // the context was canceled
)

var errorKindNames = [...]string{
	ErrUnknown:           "unknown",
	ErrAuth:              "auth",
	ErrRateLimit:         "rate_limit",
	ErrQuota:             "quota",
	ErrOverloaded:        "overloaded",
	ErrTransient:         "transient",
	ErrContextOverflow:   "context_overflow",
	ErrInvalidRequest:    "invalid_request",
	ErrNotFound:          "not_found",
	ErrContentFilter:     "content_filter",
	ErrReasoningRejected: "reasoning_rejected",
	ErrCanceled:          "canceled",
}

func (k ErrorKind) String() string {
	if int(k) < len(errorKindNames) {
		return errorKindNames[k]
	}
	return errorKindNames[ErrUnknown]
}

// Error returns the kind's name, as String does.
func (k ErrorKind) Error() string { return k.String() }

// Error is a failure from a model API.
type Error struct {
	Kind       ErrorKind
	API        string // wire API, e.g. "messages"
	Status     int    // HTTP status, 0 if none
	Code       string // provider error code, e.g. "insufficient_quota"
	Param      string // rejected request parameter, when reported
	Message    string
	RequestID  string
	RetryAfter time.Duration
	Header     http.Header
	Body       []byte
	Cause      error
}

func (e *Error) Error() string {
	msg := e.Message
	if msg == "" && e.Cause != nil {
		msg = e.Cause.Error()
	}
	s := e.Kind.String()
	if e.Status != 0 {
		s = fmt.Sprintf("%s (%d)", s, e.Status)
	}
	if e.API != "" {
		s = e.API + ": " + s
	}
	if msg == "" {
		return s
	}
	return s + ": " + msg
}

func (e *Error) Unwrap() error { return e.Cause }

// Is reports whether target is the ErrorKind of e, so errors.Is(err,
// fantasy.ErrRateLimit) works on wrapped errors.
func (e *Error) Is(target error) bool {
	k, ok := target.(ErrorKind)
	return ok && e.Kind == k
}

// Retryable reports whether the same request may succeed later.
func (e *Error) Retryable() bool {
	switch e.Kind {
	case ErrRateLimit, ErrOverloaded, ErrTransient:
		return true
	}
	return false
}

// KindOf returns the kind of err, or ErrUnknown. When a middleware wraps
// an API error in another *Error whose Kind is ErrUnknown, the kind of the
// first *Error in the chain that has one is reported, so the wrapper does
// not hide a rate limit or a canceled call.
func KindOf(err error) ErrorKind {
	if e, ok := kindError(err); ok {
		return e.Kind
	}
	if k, ok := errors.AsType[ErrorKind](err); ok {
		return k
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ErrCanceled
	}
	return ErrUnknown
}

// kindError returns the first *Error in err's chain whose Kind is not
// ErrUnknown. When every *Error is unknown it returns the outermost one,
// and it reports false when there is none at all.
func kindError(err error) (*Error, bool) {
	e, ok := errors.AsType[*Error](err)
	if !ok {
		return nil, false
	}
	for e.Kind == ErrUnknown && e.Cause != nil {
		c, ok := errors.AsType[*Error](e.Cause)
		if !ok {
			break
		}
		e = c
	}
	return e, true
}
