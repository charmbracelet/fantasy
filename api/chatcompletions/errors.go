package chatcompletions

import (
	"bytes"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/transport"
)

// codeKinds classifies error codes and types shared across compatible
// servers. A table, not a switch: the switch compiled to 4 KiB of code.
var codeKinds = [...]struct {
	code string
	kind fantasy.ErrorKind
}{
	{"context_length_exceeded", fantasy.ErrContextOverflow},
	{"string_above_max_length", fantasy.ErrContextOverflow},
	{"request_too_large", fantasy.ErrContextOverflow},
	{"insufficient_quota", fantasy.ErrQuota},
	{"billing_hard_limit_reached", fantasy.ErrQuota},
	{"insufficient_balance", fantasy.ErrQuota},
	{"rate_limit_exceeded", fantasy.ErrRateLimit},
	{"rate_limit_error", fantasy.ErrRateLimit},
	{"tokens", fantasy.ErrRateLimit},
	{"requests", fantasy.ErrRateLimit},
	{"invalid_api_key", fantasy.ErrAuth},
	{"authentication_error", fantasy.ErrAuth},
	{"permission_error", fantasy.ErrAuth},
	{"invalid_authentication", fantasy.ErrAuth},
	{"unauthorized", fantasy.ErrAuth},
	{"content_filter", fantasy.ErrContentFilter},
	{"content_policy_violation", fantasy.ErrContentFilter},
	{"model_not_found", fantasy.ErrNotFound},
	{"not_found_error", fantasy.ErrNotFound},
	{"server_error", fantasy.ErrTransient},
	{"internal_error", fantasy.ErrTransient},
	{"api_error", fantasy.ErrTransient},
	{"overloaded_error", fantasy.ErrOverloaded},
	{"overloaded", fantasy.ErrOverloaded},
	{"service_unavailable", fantasy.ErrOverloaded},
}

func codeKind(code string) (fantasy.ErrorKind, bool) {
	for _, c := range codeKinds {
		if c.code == code {
			return c.kind, true
		}
	}
	return 0, false
}

// overflowPhrases are how servers that send no code say the prompt is too
// long (OpenAI, Alibaba, Anthropic, Baseten, Bedrock, Fireworks, llama.cpp,
// Parasail, Vercel, vLLM, xAI).
var overflowPhrases = [...]string{
	"maximum context length",
	"context length exceeded",
	"context_length_exceeded",
	"prompt is too long",
	"input too long",
	"input is too long",
	"exceed context limit",
	"exceeds the available context size",
	"maximum prompt length",
	"exceeds the maximum allowed input length",
	"range of input length",
	"too many tokens",
	"exceeds the context window",
}

// quotaPhrases are how gateways that send no code say the account is out
// of money, whatever status they answer with (Hyper, OpenRouter).
var quotaPhrases = [...]string{
	"insufficient credit",
	"insufficient balance",
	"insufficient funds",
	"not enough credit",
	"out of credit",
	"credits exhausted",
	"credit balance is too low",
}

func isOverflow(msg string) bool { return hasPhrase(msg, overflowPhrases[:]) }

func hasPhrase(msg string, phrases []string) bool {
	msg = strings.ToLower(msg)
	for _, p := range phrases {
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
	var d ChunkDecoder
	s := &d.s
	s.reset(b)
	if s.peek() == '[' {
		var c Chunk
		for ok := s.firstElem(); ok; ok = s.nextElem() {
			if c.Error == nil {
				_ = d.chunk(&c) // best effort: c.Error is what is wanted
			} else {
				s.skip()
			}
		}
		if c.Error != nil && s.end() == nil {
			return *c.Error, true
		}
		return ErrorBody{}, false
	}
	var c Chunk
	if d.Decode(b, &c) != nil {
		return ErrorBody{}, false
	}
	if c.Error != nil {
		return *c.Error, true
	}
	// Some servers send the error object at the top level.
	s.reset(b)
	if e, ok := s.errorBody(); ok && s.end() == nil && e.Message != "" {
		return e, true
	}
	return ErrorBody{}, false
}

// upstream puts the upstream's own error in e when metadata.raw carries
// one, as the message in front of it says nothing: its message, type,
// param and code, or its type as the code. Text that is no error body is added to the
// message, except a page of HTML.
func (e *ErrorBody) upstream() {
	if e.raw == "" || e.raw[0] == '<' {
		return
	}
	in, ok := parseErrorBody([]byte(e.raw))
	if !ok {
		in.Message = e.Message + ": " + wire.Snippet([]byte(e.raw))
	}
	if in.Message != "" {
		e.Message = in.Message
	}
	if in.Type != "" {
		e.Type, e.Code = in.Type, in.Type
	}
	if in.Code != "" {
		e.Code = in.Code
	}
	if in.Param != "" {
		e.Param = in.Param
	}
}

// classify sets Kind from the body's code or type, then the message.
func classify(fe *fantasy.Error, e *ErrorBody) {
	fe.Code = e.Code
	if fe.Code == "" {
		fe.Code = e.Type
	}
	fe.Param = e.Param
	known := true
	if k, ok := codeKind(e.Code); ok {
		fe.Kind = k
	} else if k, ok := codeKind(e.Type); ok {
		fe.Kind = k
	} else {
		known = false
	}
	switch fe.Kind {
	case fantasy.ErrInvalidRequest, fantasy.ErrUnknown, fantasy.ErrTransient:
		if isOverflow(fe.Message) {
			fe.Kind = fantasy.ErrContextOverflow
			return
		}
		if fe.Kind != fantasy.ErrTransient && wire.ThinkingRejected(strings.ToLower(fe.Message)) {
			fe.Kind = fantasy.ErrReasoningRejected
			return
		}
	}
	// A recognized code or type wins over the message.
	switch fe.Kind {
	case fantasy.ErrInvalidRequest, fantasy.ErrUnknown, fantasy.ErrAuth, fantasy.ErrRateLimit:
		if !known && hasPhrase(fe.Message, quotaPhrases[:]) {
			fe.Kind = fantasy.ErrQuota
		}
	}
}

// statusError maps a non-2xx response.
func statusError(se *transport.StatusError) *fantasy.Error {
	e, ok := parseErrorBody(se.Body)
	e.upstream()
	msg := e.Message
	if !ok || msg == "" {
		msg = strings.TrimSpace(string(se.Body))
		if len(msg) > 512 {
			msg = msg[:512]
		}
	}
	fe := se.Classify(API, "", msg)
	classify(fe, &e)
	// OpenAI types its 503 "server_error"; the status says the service is
	// unavailable, which is what ErrOverloaded means (retryable either way).
	if se.Status == 503 && fe.Kind == fantasy.ErrTransient {
		fe.Kind = fantasy.ErrOverloaded
	}
	return fe
}

// streamErrorMessage is the message of an in-stream error that has none.
const streamErrorMessage = "error in stream"

// chunkError maps an error object sent inside a 200 stream. An unknown
// code leaves Kind ErrUnknown.
func chunkError(e *ErrorBody, data []byte) error {
	// OpenRouter reports the upstream HTTP status as a numeric code.
	kind := wire.CodeKind(e.Code)
	e.upstream()
	fe := &fantasy.Error{Kind: kind, API: API, Message: e.Message, Body: bytes.Clone(data)}
	classify(fe, e)
	if fe.Message == "" {
		fe.Message = streamErrorMessage
	}
	return fe
}

// foreignReply is the error of a 200 JSON reply that is no completion:
// whatever message, detail or code it has, else its text.
func foreignReply(data []byte) error {
	e, ok := parseErrorBody(data)
	if !ok {
		e.Message = wire.Snippet(data)
	}
	return chunkError(&e, data)
}

// streamError maps an SSE event named "error".
func streamError(data []byte) error {
	if e, ok := parseErrorBody(data); ok {
		return chunkError(&e, data)
	}
	msg := strings.TrimSpace(string(data))
	if msg == "" {
		msg = streamErrorMessage
	}
	return &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: msg, Body: bytes.Clone(data)}
}

func netError(err error) error { return transport.NetError(API, err) }
