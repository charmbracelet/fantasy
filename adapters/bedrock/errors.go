package bedrock

import (
	"bytes"
	"encoding/json/v2"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// ExceptionKind maps an AWS error or exception type to an ErrorKind. It
// accepts the eventstream form ("throttlingException"), the HTTP form
// ("ThrottlingException"), X-Amzn-ErrorType values ("Name:uri") and
// qualified __type values ("com.amazon#Name").
func ExceptionKind(code, message string) fantasy.ErrorKind {
	code, _, _ = strings.Cut(code, ":")
	if _, name, ok := strings.Cut(code, "#"); ok {
		code = name
	}
	code = strings.TrimSuffix(strings.ToLower(code), "exception")
	switch code {
	case "throttling", "toomanyrequests":
		return fantasy.ErrRateLimit
	case "serviceunavailable", "modelnotready":
		return fantasy.ErrOverloaded
	case "modelstreamerror", "internalserver", "modeltimeout", "internalfailure":
		return fantasy.ErrTransient
	case "validation":
		if strings.Contains(strings.ToLower(message), "too long") {
			return fantasy.ErrContextOverflow
		}
		return fantasy.ErrInvalidRequest
	case "accessdenied", "unrecognizedclient", "expiredtoken", "invalidsignature", "unauthorized":
		return fantasy.ErrAuth
	case "resourcenotfound":
		return fantasy.ErrNotFound
	case "servicequotaexceeded":
		return fantasy.ErrQuota
	}
	return fantasy.ErrUnknown
}

type awsError struct {
	Message string `json:"message,case:ignore"`
	Type    string `json:"__type"`
	Code    string `json:"code,case:ignore"`
}

func exceptionError(code string, payload []byte) *fantasy.Error {
	var e awsError
	_ = json.Unmarshal(payload, &e)
	code = firstNonEmpty(code, e.Code, e.Type)
	return &fantasy.Error{
		Kind:    ExceptionKind(code, e.Message),
		API:     API,
		Code:    code,
		Message: e.Message,
		Body:    bytes.Clone(payload),
	}
}

// ClassifyStatus turns a non-2xx Bedrock response into a fantasy.Error.
// Bedrock names the error in X-Amzn-ErrorType and puts {"message"} in the
// body rather than Anthropic's error envelope.
func ClassifyStatus(se *transport.StatusError) *fantasy.Error {
	var e awsError
	_ = json.Unmarshal(se.Body, &e)
	code, _, _ := strings.Cut(se.Header.Get("X-Amzn-Errortype"), ":")
	code = firstNonEmpty(code, e.Code, e.Type)
	fe := se.Classify(API, code, e.Message, nil)
	if k := ExceptionKind(code, e.Message); k != fantasy.ErrUnknown {
		fe.Kind = k
	}
	return fe
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
