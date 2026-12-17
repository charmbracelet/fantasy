package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// codeKind classifies an error code or type shared across compatible servers.
func codeKind(code string) (fantasy.ErrorKind, bool) {
	switch code {
	case "context_length_exceeded", "string_above_max_length", "request_too_large":
		return fantasy.ErrContextOverflow, true
	case "insufficient_quota", "billing_hard_limit_reached", "insufficient_balance":
		return fantasy.ErrQuota, true
	case "rate_limit_exceeded", "rate_limit_error", "tokens", "requests":
		return fantasy.ErrRateLimit, true
	case "invalid_api_key", "authentication_error", "permission_error", "invalid_authentication", "unauthorized":
		return fantasy.ErrAuth, true
	case "content_filter", "content_policy_violation":
		return fantasy.ErrContentFilter, true
	case "model_not_found", "not_found_error":
		return fantasy.ErrNotFound, true
	case "server_error", "internal_error", "api_error":
		return fantasy.ErrTransient, true
	case "overloaded_error", "overloaded", "service_unavailable":
		return fantasy.ErrOverloaded, true
	}
	return 0, false
}

// overflowPhrases are how servers that send no code say the prompt is too
// long (OpenAI, Alibaba, Baseten, Fireworks, Parasail, Vercel, vLLM).
var overflowPhrases = [...]string{
	"maximum context length",
	"context length exceeded",
	"context_length_exceeded",
	"prompt is too long",
	"input too long",
	"exceeds the maximum allowed input length",
	"range of input length",
	"too many tokens",
	"exceeds the context window",
}

func isOverflow(msg string) bool {
	msg = strings.ToLower(msg)
	for _, p := range overflowPhrases {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}

// parseErrorBody finds the error object in a response body. It accepts
// {"error":{...}}, {"error":"..."}, a top-level error object, and
// Gemini's [{"error":{...}}].
func parseErrorBody(b []byte) (ErrorBody, bool) {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '[' {
		dec := jsontext.NewDecoder(bytes.NewReader(b))
		if _, err := dec.ReadToken(); err != nil {
			return ErrorBody{}, false
		}
		v, err := dec.ReadValue()
		if err != nil {
			return ErrorBody{}, false
		}
		b = v
	}
	if len(b) == 0 || b[0] != '{' {
		return ErrorBody{}, false
	}
	var d ChunkDecoder
	var c Chunk
	if d.Decode(b, &c) != nil {
		return ErrorBody{}, false
	}
	if c.Error != nil {
		return *c.Error, true
	}
	// Some servers send the error object at the top level.
	d.buf = *bytes.NewBuffer(b)
	d.own.Reset(&d.buf, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if e, ok, err := d.errorBody(); err == nil && ok && e.Message != "" {
		return e, true
	}
	return ErrorBody{}, false
}

// classify sets Kind from the body's code or type, then the message.
func classify(fe *fantasy.Error, e ErrorBody) {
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
	switch fe.Kind {
	case fantasy.ErrInvalidRequest, fantasy.ErrUnknown, fantasy.ErrTransient:
		if isOverflow(fe.Message) {
			fe.Kind = fantasy.ErrContextOverflow
		}
	}
}

// httpError turns a non-2xx response into a *fantasy.Error.
func httpError(err error) error {
	se, ok := errors.AsType[*transport.StatusError](err)
	if !ok {
		return netError(err)
	}
	e, ok := parseErrorBody(se.Body)
	msg := e.Message
	if !ok || msg == "" {
		msg = strings.TrimSpace(string(se.Body))
		if len(msg) > 512 {
			msg = msg[:512]
		}
	}
	fe := se.Classify(API, "", msg, nil)
	classify(fe, e)
	return fe
}

// chunkError maps an error object sent inside a 200 stream.
func chunkError(e *ErrorBody, data []byte) error {
	fe := &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: e.Message, Body: bytes.Clone(data)}
	// OpenRouter reports the upstream HTTP status as a numeric code.
	if n, err := strconv.Atoi(e.Code); err == nil && n >= 400 && n < 600 {
		se := &transport.StatusError{Status: n}
		fe.Kind = se.Classify(API, "", "", nil).Kind
	}
	classify(fe, *e)
	if fe.Message == "" {
		fe.Message = "error in response stream"
	}
	return fe
}

// streamError maps an SSE event named "error".
func streamError(data []byte) error {
	if e, ok := parseErrorBody(data); ok {
		return chunkError(&e, data)
	}
	return &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: strings.TrimSpace(string(data)), Body: bytes.Clone(data)}
}

func netError(err error) error { return transport.NetError(API, err) }
