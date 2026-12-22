package responses

import (
	"bytes"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/transport"
)

// codeKinds classifies error codes and types from OpenAI, Azure, Bedrock
// and the ChatGPT backend. A table, not a switch, to keep code small.
var codeKinds = [...]struct {
	code string
	kind fantasy.ErrorKind
}{
	{"context_length_exceeded", fantasy.ErrContextOverflow},
	{"string_above_max_length", fantasy.ErrContextOverflow},
	{"insufficient_quota", fantasy.ErrQuota},
	{"billing_hard_limit_reached", fantasy.ErrQuota},
	{"usage_limit_reached", fantasy.ErrQuota}, // ChatGPT plan window; RetryAfter says when it resets
	{"usage_not_included", fantasy.ErrQuota},
	{"rate_limit_exceeded", fantasy.ErrRateLimit},
	{"invalid_api_key", fantasy.ErrAuth},
	{"authentication_error", fantasy.ErrAuth},
	{"permission_error", fantasy.ErrAuth},
	{"invalid_encrypted_content", fantasy.ErrReasoningRejected},
	{"content_filter", fantasy.ErrContentFilter},
	{"content_policy_violation", fantasy.ErrContentFilter},
	{"model_not_found", fantasy.ErrNotFound},
	{"not_found_error", fantasy.ErrNotFound},
	{"server_error", fantasy.ErrTransient},
	{"internal_error", fantasy.ErrTransient},
	{"server_is_overloaded", fantasy.ErrOverloaded},
	{"slow_down", fantasy.ErrOverloaded},
	{"overloaded", fantasy.ErrOverloaded},
}

func codeKind(code string) (fantasy.ErrorKind, bool) {
	for _, c := range codeKinds {
		if c.code == code {
			return c.kind, true
		}
	}
	return 0, false
}

// classify refines fe.Kind from the body's code, then type, then message.
func classify(fe *fantasy.Error, e *ErrorBody) {
	fe.Code = e.Code
	if fe.Code == "" {
		fe.Code = e.Type
	}
	fe.Param = e.Param
	if k, ok := codeKind(e.Code); ok {
		fe.Kind = k
	} else if k, ok := codeKind(e.Type); ok {
		fe.Kind = k
	}
	if e.ResetsInSeconds > 0 {
		fe.RetryAfter = time.Duration(e.ResetsInSeconds) * time.Second
	}
	m := strings.ToLower(e.Message)
	switch {
	case fe.Kind == fantasy.ErrReasoningRejected:
	// Bedrock: validation_error "invalid encrypted reasoning"; OpenAI
	// spells out "encrypted content ... could not be verified".
	case strings.Contains(m, "encrypted reasoning"), strings.Contains(m, "encrypted content"):
		fe.Kind = fantasy.ErrReasoningRejected
	case strings.Contains(m, "context window"), strings.Contains(m, "maximum context length"),
		strings.Contains(m, "context length"), strings.Contains(m, "too many tokens"):
		if fe.Kind == fantasy.ErrInvalidRequest || fe.Kind == fantasy.ErrUnknown {
			fe.Kind = fantasy.ErrContextOverflow
		}
	}
}

// classifyStatus maps a non-2xx response with an OpenAI-shaped body.
func classifyStatus(se *transport.StatusError) *fantasy.Error {
	e := parseError(se.Body)
	msg := e.Message
	if msg == "" {
		msg = strings.TrimSpace(string(se.Body))
		if len(msg) > 512 {
			msg = msg[:512]
		}
	}
	fe := se.Classify(API, "", msg)
	retry := fe.RetryAfter
	classify(fe, &e)
	if retry > 0 {
		fe.RetryAfter = retry // the header is more precise than resets_in_seconds
	}
	return fe
}

// streamError maps an error event or response.failed received after a
// 2xx status. A code this package does not know stays ErrUnknown, unless
// it is a number, the HTTP status some servers send there.
func streamError(e *ErrorBody, data []byte) *fantasy.Error {
	fe := &fantasy.Error{Kind: wire.CodeKind(e.Code), API: API, Message: e.Message, Body: bytes.Clone(data)}
	classify(fe, e)
	if fe.Message == "" {
		fe.Message = streamErrorMessage
	}
	return fe
}

// eventError is the error of an SSE event named "error", or of a 200 reply
// that is no Response, whatever the data: any body parseError reads, or text.
func eventError(data []byte) *fantasy.Error {
	e := parseError(data)
	if e.Type == EventError { // the event's own type, not the error's
		e.Type = ""
	}
	if e == (ErrorBody{}) {
		e.Message = wire.Snippet(data)
	}
	return streamError(&e, data)
}

// streamErrorMessage is the message of an in-stream error that has none.
const streamErrorMessage = "error in stream"
