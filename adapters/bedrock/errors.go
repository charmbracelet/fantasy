package bedrock

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/transport"
)

// exceptionKind maps an AWS error or exception type to an ErrorKind. It
// accepts the eventstream form ("throttlingException"), the HTTP form
// ("ThrottlingException"), X-Amzn-ErrorType values ("Name:uri") and
// qualified __type values ("com.amazon#Name").
func exceptionKind(code, message string) fantasy.ErrorKind {
	code, _, _ = strings.Cut(code, ":")
	if _, name, ok := strings.Cut(code, "#"); ok {
		code = name
	}
	code = strings.TrimSuffix(strings.ToLower(code), "exception")
	kind := fantasy.ErrUnknown
	switch code {
	case "throttling", "toomanyrequests":
		return fantasy.ErrRateLimit
	case "serviceunavailable", "modelnotready":
		return fantasy.ErrOverloaded
	case "operationcanceled":
		// The operation was canceled, by the caller: a retry would run a
		// request nobody asked for. Not a timeout, which is retryable.
		return fantasy.ErrCanceled
	case "modelstreamerror", "internalserver", "modeltimeout", "internalfailure",
		"modelerror": // 424: the model failed upstream; a retry may succeed
		return fantasy.ErrTransient
	case "validation":
		if strings.Contains(strings.ToLower(message), "too long") {
			return fantasy.ErrContextOverflow
		}
		kind = fantasy.ErrInvalidRequest
	case "accessdenied", "unrecognizedclient", "expiredtoken", "invalidsignature", "unauthorized":
		return fantasy.ErrAuth
	case "resourcenotfound":
		return fantasy.ErrNotFound
	case "servicequotaexceeded":
		return fantasy.ErrQuota
	}
	// The message says more than "validation", and an untyped body still
	// names the cause.
	if contextOverflow(message) {
		return fantasy.ErrContextOverflow
	}
	if wire.ThinkingRejected(strings.ToLower(message)) {
		return fantasy.ErrReasoningRejected
	}
	return kind
}

// contextOverflow reports whether a message carries one of the phrases
// api/messages recognises as a Claude context overflow: "prompt is too long"
// and "input length and max_tokens exceed context limit", or the "maximum
// context length" of OpenAI-style models. Bedrock forwards the model's
// wording, sometimes under a body that names no exception.
func contextOverflow(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, "prompt is too long") || strings.Contains(m, "exceed context limit") || strings.Contains(m, "maximum context length")
}

// Folded forms of the case-insensitive member names (see looseName).
const (
	foldMessage = "MESSAGE"
	foldCode    = "CODE"
)

// awsError is an AWS JSON error body: {"message"|"Message", "__type",
// "code"|"Code"}.
type awsError struct {
	Message string
	Type    string
	Code    string
}

// parseAWSError reads an AWS error body by hand; anything that is not a
// JSON object leaves it empty.
func parseAWSError(b []byte) (e awsError) {
	d := jsontext.NewDecoder(bytes.NewReader(b))
	if t, err := d.ReadToken(); err != nil || t.Kind() != '{' {
		return e
	}
	for d.PeekKind() == '"' {
		k, err := d.ReadToken()
		if err != nil {
			return e
		}
		name := k.String()
		if d.PeekKind() != '"' {
			if d.SkipValue() != nil {
				return e
			}
			continue
		}
		v, err := d.ReadToken()
		if err != nil {
			return e
		}
		switch {
		case name == "__type":
			e.Type = v.String()
		case looseName(name) == foldMessage:
			e.Message = v.String()
		case looseName(name) == foldCode:
			e.Code = v.String()
		}
	}
	return e
}

// looseName folds a member name exactly as encoding/json/v2 does for
// case:ignore: ASCII '_' and '-' are dropped and every rune is mapped to the
// smallest rune of its unicode.SimpleFold orbit, so "MESSAGE", "Message"
// and "mes_sage" all match. Names from AWS are ASCII; the full fold keeps
// the old json.Unmarshal behavior for anything else.
func looseName(s string) string {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r == '_' || r == '-' {
			continue
		}
		for {
			r2 := unicode.SimpleFold(r)
			if r2 <= r {
				r = r2
				break
			}
			r = r2
		}
		out = utf8.AppendRune(out, r)
	}
	return string(out)
}

// exceptionError is an exception message received mid-stream.
func exceptionError(api, code string, payload []byte) *fantasy.Error {
	e := parseAWSError(payload)
	code = cmp.Or(code, e.Code, e.Type)
	return &fantasy.Error{
		Kind:    exceptionKind(code, e.Message),
		API:     api,
		Code:    code,
		Message: cmp.Or(e.Message, streamErrorMessage),
		Body:    bytes.Clone(payload),
	}
}

// streamErrorMessage is the message of an in-stream error that has none,
// as the api packages word it.
const streamErrorMessage = "error in stream"

// classifyStatus turns a non-2xx Bedrock response into a fantasy.Error for
// wire API api. Bedrock names the error in X-Amzn-ErrorType and puts
// {"message"} in the body rather than the API's own error envelope.
func classifyStatus(se *transport.StatusError, api string) *fantasy.Error {
	e := parseAWSError(se.Body)
	code, _, _ := strings.Cut(se.Header.Get("X-Amzn-Errortype"), ":")
	code = cmp.Or(code, e.Code, e.Type)
	fe := se.Classify(api, code, e.Message)
	if k := exceptionKind(code, e.Message); k != fantasy.ErrUnknown {
		fe.Kind = k
	}
	return fe
}
