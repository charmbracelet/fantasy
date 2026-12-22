package generatecontent

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/internal/wire"
)

// EncodeOptions configures the server-side encoders, EncodeResponse and
// NewStreamEncoder. The zero value reports what the response does.
type EncodeOptions struct {
	// ID is the reply's responseId; empty means the response's own, or a generated
	// one when it has none.
	ID string
	// Model is the reply's modelVersion; empty means the response's own.
	// Set it so a gateway does not leak its upstream's model name.
	Model string
	// JSONArray frames a stream as the JSON array streamGenerateContent
	// answers without alt=sse: `[`, then `{...}` chunks separated by commas,
	// written as they come, then `]`. Off, each chunk is an SSE `data: {...}`
	// event, the shape of ?alt=sse, which is what this package's client asks
	// for. A whole reply is the same either way.
	JSONArray bool
}

// EncodeResponse encodes a collected fantasy response as one
// GenerateContentResponse: candidates[0].content holds the reply's parts
// as a model turn (text parts as text, a reasoning part made by this API
// as a thought part with its signature, or as the signature alone before
// the part it signs, a tool call as a functionCall with its id and
// arguments, and a provider part made by this API as it came; a part
// another API produced, that fantasy cannot write here, is left out),
// finishReason is the finish (MAX_TOKENS when a tool call was cut off),
// and usageMetadata, modelVersion and responseId are the response's.
func EncodeResponse(resp *fantasy.Response, opts EncodeOptions) ([]byte, error) {
	if resp == nil {
		return nil, invalid("response", "response must not be nil")
	}
	var e enc
	var usage UsageMetadata
	if !resp.Usage.IsZero() {
		usage = serverUsage(resp.Usage)
	}
	e.reply(func() { e.replyParts(resp.Message.Parts) }, replyFinish(resp.Finish, resp.Info.FinishRaw, cutOff(resp.Message.Parts)), resp.Info.FinishMessage, usage, servercodec.NewID("", cmp.Or(opts.ID, resp.Info.ID), true), cmp.Or(opts.Model, resp.Info.Model))
	if e.Err != nil {
		return nil, e.Err // the bytes so far are not JSON
	}
	return e.B, nil
}

// cutOff reports whether a tool call in parts was cut off.
func cutOff(parts []fantasy.Part) bool {
	for i := range parts {
		if p := &parts[i]; p.Kind == fantasy.PartToolCall && p.ToolCall != nil && p.ToolCall.Invalid {
			return true
		}
	}
	return false
}

// reply writes a GenerateContentResponse: candidates[0].content as a model
// turn whose parts writeParts writes, the finish reason when finish is
// set, and the usage, model and id when given.
func (e *enc) reply(writeParts func(), finish, finishMessage string, usage UsageMetadata, id, model string) {
	e.B = append(e.B, replyHead...)
	writeParts()
	e.replyTail(finish, finishMessage, usage, id, model)
}

// replyHead is a GenerateContentResponse up to the parts of its model turn.
const replyHead = `{"candidates":[{"content":{"role":"model","parts":[`

// replyTail closes the parts and writes the rest of the response: the
// finish reason when finish is set, and the usage (none when zero), model
// and id when given.
func (e *enc) replyTail(finish, finishMessage string, usage UsageMetadata, id, model string) {
	e.B = append(e.B, ']', '}')
	if finish != "" {
		e.B = append(e.B, `,"finishReason":`...)
		e.Str(finish)
		if finishMessage != "" {
			e.B = append(e.B, `,"finishMessage":`...)
			e.Str(finishMessage)
		}
	}
	e.B = append(e.B, `,"index":0}]`...)
	if usage != (UsageMetadata{}) {
		e.B = append(e.B, `,"usageMetadata":`...)
		e.B = usage.json(e.B)
	}
	if model != "" {
		e.B = append(e.B, `,"modelVersion":`...)
		e.Str(model)
	}
	if id != "" {
		e.B = append(e.B, `,"responseId":`...)
		e.Str(id)
	}
	e.B = append(e.B, '}')
}

// replyParts writes parts as the parts of a model turn, each as
// replyPart writes it.
func (e *enc) replyParts(parts []fantasy.Part) {
	n := 0
	cut := -1 // position of a call cut off by max tokens, once written
	for i := range parts {
		var pe enc
		isCut := cutOff(parts[i : i+1])
		if !pe.replyPart(&parts[i]) || pe.Err != nil {
			if pe.Err != nil {
				e.Fail(pe.Err)
				return
			}
			continue
		}
		if isCut {
			cut = n
		}
		if n > 0 {
			e.B = append(e.B, ',')
		}
		n++
		e.B = append(e.B, pe.B...)
	}
	// The client reads a call as Invalid only when the finish reason follows
	// it: a part after a cut-off call would make it a call to run.
	if cut >= 0 && cut != n-1 {
		e.Fail(invalid("response", "a tool call cut off by max tokens must be the last part"))
	}
}

// serverUsage is u as usageMetadata, the inverse of mapUsage: the
// documented total is prompt + tool use + candidates + thoughts, so
// candidates leaves the thoughts out and the client adds them back when
// the total says so.
func serverUsage(u fantasy.Usage) UsageMetadata {
	m := UsageMetadata{PromptTokenCount: u.InputTokens, CachedContentTokenCount: u.CacheReadTokens, ThoughtsTokenCount: u.ReasoningTokens}
	m.CandidatesTokenCount = max(u.OutputTokens-u.ReasoningTokens, 0)
	m.TotalTokenCount = u.InputTokens + m.CandidatesTokenCount + u.ReasoningTokens
	return m
}

// replyPart writes p as one part of a model turn, and reports whether it
// wrote one. A reasoning or provider part is written only when this API
// made it, a reasoning part only when it has text or a signature, and a
// text part only when it has text: the client's converter drops the rest,
// so none of them could be read back.
func (e *enc) replyPart(p *fantasy.Part) bool {
	switch p.Kind {
	case fantasy.PartText:
		if p.Text == "" {
			return false
		}
		o := e.Object(nil)
		o.StrAlways("text", p.Text)
		o.End()
	case fantasy.PartReasoning:
		r := p.Reasoning
		if r == nil || !r.From(API, "") || r.Text == "" && len(r.Signature) == 0 {
			return false
		}
		o := e.Object(nil)
		o.StrAlways("text", r.Text)
		if r.Text != "" {
			o.Flag("thought", true)
		}
		if len(r.Signature) > 0 && o.Name("thoughtSignature") {
			e.base64(r.Signature)
		}
		o.End()
	case fantasy.PartToolCall:
		c := p.ToolCall
		if c == nil {
			return false
		}
		if c.Name == "" {
			e.Fail(invalid("response", "a tool call has no name"))
			return false
		}
		o := e.Object(nil)
		if o.Name("functionCall") {
			f := e.Object(nil)
			f.Str("id", c.ID)
			f.StrAlways("name", c.Name)
			f.Key("args")
			e.callArgs(c)
			f.End()
		}
		o.End()
	case fantasy.PartFile:
		f := p.File
		if f == nil || f.MediaType == "" {
			return false
		}
		o := e.Object(nil)
		if o.Name(dataMember(f)) {
			b := e.Object(nil)
			b.StrAlways("mimeType", f.MediaType)
			if f.URL != "" {
				b.StrAlways("fileUri", f.URL)
			} else {
				b.Key("data")
				e.base64(f.Data)
			}
			b.End()
		}
		o.End()
	case fantasy.PartProvider:
		v := p.Provider
		if v == nil || !v.From(API, "") || !servercodec.IsObject(v.Data) {
			return false
		}
		e.Raw(v.Data)
	default:
		return false
	}
	return true
}

// dataMember is the part member a file goes back as, the one the client
// sends: a reference, or the bytes themselves.
func dataMember(f *fantasy.File) string {
	if f.URL != "" {
		return "fileData"
	}
	return "inlineData"
}

// callArgs writes a tool call's arguments: its input as it is for a call
// that ran, and for one that was cut off the partial arguments as they
// were, as JSON when they parse and as a string when they do not; the
// MAX_TOKENS finish is what makes the client read the call back as
// Invalid.
func (e *enc) callArgs(c *fantasy.ToolCall) {
	args := c.Input
	if !c.Invalid {
		if !servercodec.IsObject(args) {
			args = jsontext.Value("{}") // the call never ran
		}
		e.Raw(args)
		return
	}
	var s string
	if args.Kind() == '"' {
		b, _ := jsontext.AppendUnquote(nil, args)
		s = string(b)
	} else if args.IsValid() {
		s = string(args)
	}
	if jsontext.Value(s).IsValid() {
		e.Raw(jsontext.Value(s))
	} else {
		e.Str(s)
	}
}

// replyFinish is the finishReason of a finish, the API's own reason when
// it is one of the API's, else the one the mapped reason corresponds to.
// A tool call cut off by max tokens is reported as MAX_TOKENS, whatever
// the finish says, which is how the API reports one and how the client
// reads one back as Invalid.
func replyFinish(f fantasy.FinishReason, raw string, cut bool) string {
	if cut {
		return FinishMaxTokens
	}
	if isFinishName(raw) {
		return raw
	}
	switch f {
	case fantasy.FinishStop, fantasy.FinishToolCalls:
		return FinishStop
	case fantasy.FinishLength:
		return FinishMaxTokens
	case fantasy.FinishContentFilter:
		return FinishSafety
	}
	return FinishOther // unknown, or unset
}

// isFinishName reports whether s is a finish reason this API names.
func isFinishName(s string) bool {
	for _, n := range names[2:] {
		if s == n {
			return true
		}
	}
	switch s {
	case FinishImageProhibitedContent, FinishImageRecitation, FinishUnexpectedToolCall, FinishTooManyToolCalls, FinishMissingThoughtSignature:
		return true
	}
	return false
}

// EncodeError returns the API's error reply: the HTTP status implied by
// fantasy.KindOf, a header holding Retry-After when err says how long to
// wait, and a google.rpc.Status body (the API's error envelope). The
// message of a *fantasy.Error is the provider's own text and is kept only
// for a kind about the client's own request (an invalid request, a context
// overflow, a content filter or rejected reasoning); every other kind gets
// the API's own wording. For a kind the client's
// classification reads from the words of the message alone (a context
// overflow, a content filter, a rejected thought signature), a kept message
// without those words gets the API's wording for the kind in front of it,
// so the kind is not lost on the way. Any other error text (account and
// upstream details, dial addresses, URLs with credentials, causes) stays
// inside the gateway.
//
// The envelope is shaped so that this package's client reads the error
// back as it went in, using what a client of the real API is given too:
//
//   - Every kind but ErrUnknown comes back as itself. A quota error
//     carries a QuotaFailure detail naming a daily quota, which is how the
//     API tells a quota from a rate limit, and a RetryAfter goes in a
//     RetryInfo detail, from which the client reads the delay.
//   - A canceled request goes out as CANCELLED (499) and reads back as
//     ErrCanceled, which is never retried.
//
// Known losses:
//
//   - ErrUnknown reads back as ErrTransient, which a client may retry: the
//     envelope has no code for a failure of no known kind, so it goes out
//     as INTERNAL (500), the API's own shape for one.
//   - A deadline reads back as ErrTransient: KindOf reports
//     context.DeadlineExceeded as ErrCanceled, but it is the upstream
//     request that timed out, so it goes out as DEADLINE_EXCEEDED (504),
//     the kind of a timeout for the caller.
func EncodeError(err error) (status int, header http.Header, body []byte) {
	st := serverStatus(err)
	var e enc
	writeStatus(&e, st)
	return st.Code, servercodec.ErrorHeader(err), e.B
}

// writeStatus appends the API's error envelope: a google.rpc.Status under
// "error", as the API answers a failed request and a stream that fails
// midway.
func writeStatus(e *enc, st Status) {
	o := e.Object(nil)
	if o.Name("error") {
		eo := e.Object(nil)
		eo.Int("code", int64(st.Code))
		eo.StrAlways("message", st.Message)
		eo.StrAlways("status", st.Status)
		if len(st.Details) > 0 {
			eo.Key("details")
			e.List(len(st.Details), func(i int) { e.Raw(st.Details[i]) })
		}
		eo.End()
	}
	o.End()
}

// serverStatus maps err to the API's error envelope. Status is the
// canonical code name the client's own classification reads, so each kind
// has the name it maps back to that kind, and Details carry what the name
// alone cannot say (see EncodeError).
func serverStatus(err error) Status {
	kind := fantasy.KindOf(err)
	st := Status{Status: "INTERNAL", Code: 500}
	switch kind {
	case fantasy.ErrAuth:
		st.Status, st.Code = "UNAUTHENTICATED", 401
	case fantasy.ErrRateLimit:
		st.Status, st.Code = "RESOURCE_EXHAUSTED", 429
	case fantasy.ErrQuota:
		st.Status, st.Code = "RESOURCE_EXHAUSTED", 429
		st.Details = append(st.Details, jsontext.Value(quotaFailureDetail))
	case fantasy.ErrOverloaded:
		st.Status, st.Code = "UNAVAILABLE", 503
	case fantasy.ErrTransient:
		st.Status, st.Code = "INTERNAL", 500
	case fantasy.ErrContextOverflow:
		st.Status, st.Code = "INVALID_ARGUMENT", 400
	case fantasy.ErrInvalidRequest:
		st.Status, st.Code = "INVALID_ARGUMENT", 400
	case fantasy.ErrNotFound:
		st.Status, st.Code = "NOT_FOUND", 404
	case fantasy.ErrContentFilter:
		st.Status, st.Code = "FAILED_PRECONDITION", 400
	case fantasy.ErrReasoningRejected:
		st.Status, st.Code = "INVALID_ARGUMENT", 400
	case fantasy.ErrCanceled:
		st.Status, st.Code = "CANCELLED", 499
	}
	if errors.Is(err, context.DeadlineExceeded) {
		st.Status, st.Code = "DEADLINE_EXCEEDED", 504
	}
	// RetryAfter is read off the error that carries the kind, as the retry
	// policy reads it, whatever wraps that error.
	if ke := servercodec.KindError(err); ke != nil && ke.RetryAfter > 0 {
		st.Details = append(st.Details, retryInfoDetail(ke.RetryAfter))
	}
	// The message is the provider's own text, from the outermost *Error,
	// when it is one the client may see.
	own, msg := statusMessage(kind, st.Code), wire.PublicMessage(kind, wire.OuterError(err))
	switch {
	case msg == "":
		st.Message = own
	case namesKind(kind, msg):
		st.Message = msg
	default:
		st.Message = own + ": " + msg
	}
	return st
}

// quotaFailureDetail is the QuotaFailure detail of a quota error: one
// violation against a daily quota id, the shape the API's own daily and
// spending limits come in and the client tells a quota by.
const quotaFailureDetail = `{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerDayPerProjectPerModel"}]}`

// retryInfoDetail is a RetryInfo detail, the API's own carrier of how
// long to wait before a retry. A protobuf duration is decimal seconds with
// at most nine fractional digits ("0.5s", "90s"), which neither
// time.Duration.String nor a float's shortest spelling keeps to.
func retryInfoDetail(d time.Duration) jsontext.Value {
	secs := strconv.FormatFloat(d.Seconds(), 'f', 9, 64)
	secs = strings.TrimRight(strings.TrimRight(secs, "0"), ".")
	var e enc
	o := e.Object(nil)
	o.StrAlways("@type", "type.googleapis.com/google.rpc.RetryInfo")
	o.StrAlways("retryDelay", secs+"s")
	o.End()
	return jsontext.Value(e.B)
}

// namesKind reports whether msg, the message of an error of kind, lets the
// client's classification read that kind back from it. Every kind but
// three is read from the status name alone; those three Google reports
// under a status it also uses for other failures, and names by message.
func namesKind(kind fantasy.ErrorKind, msg string) bool {
	m := strings.ToLower(msg)
	switch kind {
	case fantasy.ErrContextOverflow:
		return contextOverflowMessage(m)
	case fantasy.ErrContentFilter:
		return blockedMessage(m)
	case fantasy.ErrReasoningRejected:
		return signatureMessage(m)
	}
	return true
}

// statusMessage is the message of an error that carries none, in the
// words the API's own errors use where it has them.
func statusMessage(kind fantasy.ErrorKind, status int) string {
	switch {
	case kind == fantasy.ErrAuth:
		return "API key not valid. Please pass a valid API key."
	case kind == fantasy.ErrRateLimit:
		return "the rate limit for this model was exceeded; retry later"
	case kind == fantasy.ErrQuota:
		return "the quota for this model was exceeded"
	case kind == fantasy.ErrOverloaded:
		return "the model is overloaded. Please try again later."
	case kind == fantasy.ErrContextOverflow:
		return "the input token count exceeds the maximum number of tokens allowed for this model"
	case kind == fantasy.ErrContentFilter:
		return "the request was blocked"
	case kind == fantasy.ErrReasoningRejected:
		return "a replayed thought signature was rejected"
	case kind == fantasy.ErrInvalidRequest:
		return "the request was rejected"
	case kind == fantasy.ErrNotFound:
		return "the model or endpoint was not found"
	case status == 499:
		return "request cancelled by the client"
	case status == 504:
		return "the upstream request timed out"
	case kind == fantasy.ErrUnknown || kind == fantasy.ErrTransient:
		return "upstream request failed"
	}
	return "internal error"
}
