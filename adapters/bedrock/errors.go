package bedrock

import (
	"bytes"
	"encoding/json/jsontext"
	"strings"
	"unicode"
	"unicode/utf8"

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

func exceptionError(code string, payload []byte) *fantasy.Error {
	e := parseAWSError(payload)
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
	e := parseAWSError(se.Body)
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
