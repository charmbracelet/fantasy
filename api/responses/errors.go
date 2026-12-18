package responses

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"time"

	"charm.land/fantasy/v2"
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

// statusError turns a non-2xx response into a *fantasy.Error.
func statusError(err error) error {
	se, ok := errors.AsType[*transport.StatusError](err)
	if !ok {
		return transport.NetError(API, err)
	}
	return ClassifyStatus(se)
}

// ClassifyStatus maps a non-2xx response with an OpenAI-shaped body, for
// adapters that wrap this API.
func ClassifyStatus(se *transport.StatusError) *fantasy.Error {
	e := parseError(se.Body)
	msg := e.Message
	if msg == "" {
		msg = strings.TrimSpace(string(se.Body))
		if len(msg) > 512 {
			msg = msg[:512]
		}
	}
	fe := se.Classify(API, "", msg, nil)
	retry := fe.RetryAfter
	classify(fe, &e)
	if retry > 0 {
		fe.RetryAfter = retry // the header is more precise than resets_in_seconds
	}
	return fe
}

// streamError maps an error event or response.failed received after a
// 2xx status. A failure the server reports without a known code is
// transient: response.failed most often means a server-side fault.
func streamError(e *ErrorBody, data []byte, resp *http.Response) *fantasy.Error {
	fe := &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: e.Message, Body: bytes.Clone(data)}
	classify(fe, e)
	if fe.Kind == fantasy.ErrUnknown {
		fe.Kind = fantasy.ErrTransient
	}
	if resp != nil {
		fe.Header = resp.Header
		fe.RequestID = requestID(resp.Header)
	}
	if fe.Message == "" {
		fe.Message = "error in response stream"
	}
	return fe
}

func requestID(h http.Header) string {
	for _, k := range [...]string{"X-Request-Id", "X-Oai-Request-Id", "X-Amzn-Requestid", "Apim-Request-Id"} {
		if v := h.Get(k); v != "" {
			return v
		}
	}
	return ""
}
