package generatecontent

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/transport"
)

// statusError turns a non-2xx response into a *fantasy.Error.
func statusError(err error) error {
	se, ok := errors.AsType[*transport.StatusError](err)
	if !ok {
		return transport.NetError(API, err)
	}
	st := parseError(se.Body)
	fe := se.Classify(API, st.Status, st.Message, nil)
	refine(fe, &st)
	return fe
}

// statusFromBody is an error object received inside a 2xx stream. Its
// code may be a gRPC code (3, 16), not an HTTP status, so Status stays 0 and the
// canonical name goes in Code.
func statusFromBody(st *Status, h http.Header) *fantasy.Error {
	fe := &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Code: st.Status, Message: st.Message, Header: h}
	if fe.Message == "" {
		fe.Message = "stream error"
	}
	refine(fe, st)
	return fe
}

// refine sets the kind from the canonical status, error details and
// message, and RetryAfter from a RetryInfo detail.
func refine(fe *fantasy.Error, st *Status) {
	d := details(st.Details)
	if d.retry > 0 && fe.RetryAfter == 0 {
		fe.RetryAfter = d.retry
	}
	m := strings.ToLower(st.Message)
	switch st.Status {
	case "UNAUTHENTICATED", "PERMISSION_DENIED":
		fe.Kind = fantasy.ErrAuth
	case "NOT_FOUND":
		fe.Kind = fantasy.ErrNotFound
	case "RESOURCE_EXHAUSTED":
		// Every 429 says "exceeded your current quota"; the quota ids tell a
		// per-minute limit from a daily or spending cap.
		fe.Kind = fantasy.ErrRateLimit
		if d.daily || strings.Contains(m, "prepayment") || strings.Contains(m, "spending cap") {
			fe.Kind = fantasy.ErrQuota
		}
	case "UNAVAILABLE":
		fe.Kind = fantasy.ErrOverloaded
	case "INTERNAL", "DEADLINE_EXCEEDED", "CANCELLED":
		fe.Kind = fantasy.ErrTransient
	case "INVALID_ARGUMENT", "FAILED_PRECONDITION":
		switch {
		case d.reason == "API_KEY_INVALID" || strings.Contains(m, "api key not valid"):
			fe.Kind = fantasy.ErrAuth
		case strings.Contains(m, "input token count") && strings.Contains(m, "exceeds"),
			strings.Contains(m, "context length") || strings.Contains(m, "too many tokens"):
			fe.Kind = fantasy.ErrContextOverflow
		case strings.Contains(m, "thought_signature") || strings.Contains(m, "thought signature"):
			fe.Kind = fantasy.ErrReasoningRejected
		default:
			fe.Kind = fantasy.ErrInvalidRequest
		}
	}
	if d.reason != "" && fe.Code == "" {
		fe.Code = d.reason
	}
}

type detailInfo struct {
	reason string
	daily  bool
	retry  time.Duration
}

// details reads the google.rpc detail objects the classification uses:
// ErrorInfo.reason, QuotaFailure quota ids and RetryInfo.retryDelay.
func details(ds []jsontext.Value) detailInfo {
	var out detailInfo
	var s []byte
	for _, v := range ds {
		d := jsontext.NewDecoder(bytes.NewReader(v))
		_ = jsonr.Object(d, &s, API, func(name []byte) (err error) {
			switch string(name) {
			case "reason":
				out.reason, err = jsonr.String(d, &s, API)
			case "retryDelay":
				var r string
				if r, err = jsonr.String(d, &s, API); err == nil {
					if dur, perr := time.ParseDuration(r); perr == nil && dur > 0 {
						out.retry = dur
					}
				}
			case "violations":
				err = array(d, func() error {
					return jsonr.Object(d, &s, API, func(name []byte) error {
						if string(name) != "quotaId" {
							return d.SkipValue()
						}
						id, err := jsonr.String(d, &s, API)
						if strings.Contains(id, "PerDay") {
							out.daily = true
						}
						return err
					})
				})
			default:
				err = d.SkipValue()
			}
			return err
		})
	}
	return out
}
