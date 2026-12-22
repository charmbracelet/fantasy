package generatecontent

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/transport"
)

// statusError classifies a non-2xx response with a google.rpc.Status body.
func statusError(se *transport.StatusError) *fantasy.Error {
	st := parseError(se.Body)
	fe := se.Classify(API, st.Status, st.Message)
	refine(fe, &st)
	return fe
}

// statusFromBody is an error object received inside a 2xx stream. Its
// code may be a gRPC code (3, 16), not an HTTP status, so Status stays 0 and the
// canonical name goes in Code; without a name, a code that can only be an
// HTTP status gives the kind.
func statusFromBody(st *Status) *fantasy.Error {
	kind := fantasy.ErrUnknown
	if st.Status == "" {
		kind = wire.StatusKind(st.Code)
	}
	fe := &fantasy.Error{Kind: kind, API: API, Code: st.Status, Message: cmp.Or(st.Message, streamErrorMessage)}
	refine(fe, st)
	return fe
}

// replyError reports a 200 JSON body that is no Response, some gateway's
// {"message":"Unauthorized"}, which would otherwise replay as a stream cut
// short and be retried. A number in its code is read as an HTTP status.
func replyError(rs []Response, reply []byte) *fantasy.Error {
	for i := range rs {
		r := &rs[i]
		if len(r.Candidates) > 0 || r.Error != nil || r.PromptFeedback.BlockReason != "" ||
			r.ResponseID != "" || r.UsageMetadata != (UsageMetadata{}) {
			return nil
		}
	}
	if len(rs) == 0 {
		return nil
	}
	m := rs[0].Extra["message"]
	if m.Kind() != '"' {
		m = rs[0].Extra["detail"]
	}
	var msg []byte
	if m.Kind() == '"' {
		msg, _ = jsontext.AppendUnquote(nil, m)
	}
	return &fantasy.Error{
		Kind:    wire.CodeKind(string(rs[0].Extra["code"])),
		API:     API,
		Message: cmp.Or(string(msg), wire.Snippet(reply)),
		Body:    reply,
	}
}

// streamErrorMessage is the message of an in-stream error that has none.
const streamErrorMessage = "error in stream"

// refine sets the kind from the canonical status, error details and
// message, and RetryAfter from a RetryInfo detail. The kinds Google's
// canonical names do not tell apart it reads the way Google reports them:
// from an ErrorInfo reason, or from the words of the message (see
// blockedMessage, contextOverflowMessage and signatureMessage, which the
// server encoder also writes an envelope to match).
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
	case "INTERNAL", "DEADLINE_EXCEEDED":
		fe.Kind = fantasy.ErrTransient
	case "CANCELLED":
		// The operation was cancelled, by the caller: a retry would run
		// a request nobody asked for.
		fe.Kind = fantasy.ErrCanceled
	case "INVALID_ARGUMENT", "FAILED_PRECONDITION":
		switch {
		case d.reason == "API_KEY_INVALID" || strings.Contains(m, "api key not valid"):
			fe.Kind = fantasy.ErrAuth
		case contextOverflowMessage(m):
			fe.Kind = fantasy.ErrContextOverflow
		case signatureMessage(m):
			fe.Kind = fantasy.ErrReasoningRejected
		case blockedMessage(m):
			fe.Kind = fantasy.ErrContentFilter
		default:
			fe.Kind = fantasy.ErrInvalidRequest
		}
	}
	if d.reason != "" && fe.Code == "" {
		fe.Code = d.reason
	}
}

// blockedMessage reports whether m, a lowercased INVALID_ARGUMENT or
// FAILED_PRECONDITION message, says the request was blocked by a filter:
// Google's wording for a safety, recitation or other block ("blocked by
// safety", "was blocked"), the failure the API otherwise reports in band
// as a block or finish reason.
func blockedMessage(m string) bool { return strings.Contains(m, "blocked") }

// contextOverflowMessage reports whether m says the input is too long, in
// Google's wording or the wording of another API a gateway forwards.
func contextOverflowMessage(m string) bool {
	return strings.Contains(m, "input token count") && strings.Contains(m, "exceeds") ||
		strings.Contains(m, "context length") || strings.Contains(m, "too many tokens")
}

// signatureMessage reports whether m says a thought signature was missing
// or rejected.
func signatureMessage(m string) bool {
	return strings.Contains(m, "thought_signature") || strings.Contains(m, "thought signature")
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
