package responses

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/internal/wire"
)

// EncodeOptions configures the server-side encoders, EncodeResponse and
// NewStreamEncoder. The zero value reports what the response does.
type EncodeOptions struct {
	// ID is the reply's id; empty means the response's own, or a generated
	// one when it has none.
	ID string
	// Model is the model the reply names; empty means the response's own.
	// Set it so a gateway does not leak its upstream's model name.
	Model string
	// RejectForeignProvider makes a stream refuse a provider part another
	// API made, with ErrInvalidRequest when it starts. Off, the part is left
	// out and the stream goes on, as a whole reply always leaves it out and
	// as the other APIs' encoders do.
	RejectForeignProvider bool
}

// EncodeResponse encodes a collected fantasy response as one Response
// object: its output holds one message item per text part (with the
// part's annotations), one reasoning item per reasoning part (its id,
// summary text and encrypted content), one function_call item per tool
// call and a provider part made by this API as the item it came from; one
// from another API has no Responses shape and is left out. Reasoning
// another API made (not Reasoning.From with this API) is written text-only,
// without its encrypted_content or id: they are that API's to replay, so
// the item is not replayable here. A reasoning part with no Reasoning has
// nothing to write and is left out too. Every item gets an id, the one it
// carried or a generated msg_, rs_ or fc_ id, except reasoning another API
// made. The response members that echo the request (tools, temperature, ...)
// are not sent, and neither is what the model reported beyond status, usage
// and output.
//
// A tool call marked Invalid was cut off: its item has status incomplete
// with the partial arguments, and the response stops on max_output_tokens. A
// finish of no known reason is incomplete with the reason unknown.
func EncodeResponse(resp *fantasy.Response, opts EncodeOptions) ([]byte, error) {
	if resp == nil {
		return nil, invalid("response", "response must not be nil")
	}
	r := serverReply{id: servercodec.NewID("resp_", cmp.Or(opts.ID, resp.Info.ID), false), model: cmp.Or(opts.Model, resp.Info.Model), created: time.Now().Unix()}
	if !resp.Usage.IsZero() {
		u := serverUsage(resp.Usage)
		r.usage = &u
	}
	cut := false
	var item enc
	for i := range resp.Message.Parts {
		it, ok := replyItem(&resp.Message.Parts[i])
		if !ok {
			continue
		}
		cut = cut || it.invalid
		item.B = item.B[:0]
		item.outputItem(it)
		if item.Err != nil {
			return nil, item.Err
		}
		r.output = appendItem(r.output, item.B)
	}
	r.status, r.reason = replyStatus(resp.Finish, resp.Info.FinishRaw, cut)
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, 256+len(r.output))}}
	e.reply(&r)
	if e.Err != nil {
		return nil, e.Err // the bytes so far are not JSON
	}
	return e.B, nil
}

// replyItem is part p as a finished output item; ok is false for a part
// with no Responses shape.
func replyItem(p *fantasy.Part) (it *serverItem, ok bool) {
	it = &serverItem{kind: p.Kind, open: true}
	switch p.Kind {
	case fantasy.PartText:
		it.id, it.text = servercodec.NewID("msg_", "", false), p.Text
		it.annots = wireAnnotations(p.Annotations)
	case fantasy.PartReasoning:
		r := p.Reasoning
		if r == nil {
			return nil, false // no reasoning to carry
		}
		it.text = r.Text
		// Another API's reasoning is text-only: its encrypted content and
		// id are that API's to replay.
		if r.From(API, "") {
			it.id, it.enc = servercodec.NewID("rs_", r.ID, false), string(r.Encrypted)
		}
	case fantasy.PartToolCall:
		if p.ToolCall == nil {
			return nil, false
		}
		it.id, it.callID, it.name = servercodec.NewID("fc_", p.ToolCall.ItemID, false), p.ToolCall.ID, p.ToolCall.Name
		it.text, it.invalid = servercodec.ValidUTF8(arguments(p.ToolCall)), p.ToolCall.Invalid
	case fantasy.PartProvider:
		if p.Provider == nil || !p.Provider.From(API, "") || !servercodec.IsObject(p.Provider.Data) {
			return nil, false
		}
		it.raw = p.Provider.Data
	default:
		return nil, false
	}
	return it, true
}

// replyStatus is the status of a reply and, when it is incomplete, why. A
// finish without a known reason is not reported as a finished turn: unknown is
// not one of the API's reasons, so a client reads it as such. A tool call cut
// off forces max_output_tokens, whatever the finish says, and a content filter
// that the API itself called completed (a refusal) stays so.
func replyStatus(finish fantasy.FinishReason, raw string, cut bool) (status, reason string) {
	switch {
	case cut || finish == fantasy.FinishLength:
		return "incomplete", "max_output_tokens"
	case finish == fantasy.FinishContentFilter && raw != "completed":
		return "incomplete", "content_filter"
	case finish <= fantasy.FinishUnknown:
		return "incomplete", "unknown"
	}
	return "completed", ""
}

// appendItem adds an item's JSON to the comma-separated list of a reply's
// output.
func appendItem(output, b []byte) []byte {
	if len(output) > 0 {
		output = append(output, ',')
	}
	return append(output, b...)
}

// serverReply is a response object on the wire.
type serverReply struct {
	id, model, status, reason string
	created                   int64
	// output is the JSON of the finished items, without the brackets.
	output  []byte
	usage   *Usage
	failure *ErrorBody
}

// reply writes the response object of a lifecycle event or a whole reply.
func (e *enc) reply(r *serverReply) {
	o := e.Object(nil)
	o.StrAlways("id", r.id)
	o.StrAlways("object", "response")
	o.Int("created_at", r.created)
	o.StrAlways("status", r.status)
	o.StrAlways("model", r.model)
	if o.Name("error") {
		if r.failure == nil {
			e.B = append(e.B, "null"...)
		} else {
			eo := e.Object(nil)
			eo.StrAlways("code", r.failure.Code)
			eo.StrAlways("message", r.failure.Message)
			eo.Str("param", r.failure.Param)
			eo.End()
		}
	}
	if o.Name("incomplete_details") {
		if r.reason == "" {
			e.B = append(e.B, "null"...)
		} else {
			eo := e.Object(nil)
			eo.StrAlways("reason", r.reason)
			eo.End()
		}
	}
	if o.Name("output") {
		e.B = append(e.B, '[')
		e.B = append(e.B, r.output...)
		e.B = append(e.B, ']')
	}
	if r.usage != nil && o.Name("usage") {
		e.serverUsage(r.usage)
	}
	o.End()
}

// serverUsage is u as the API counts them: input tokens include the
// cached ones, which are broken out separately.
func serverUsage(u fantasy.Usage) Usage {
	return Usage{
		InputTokens:         u.InputTokens,
		InputTokensDetails:  InputTokensDetails{CachedTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens},
		OutputTokens:        u.OutputTokens,
		OutputTokensDetails: OutputTokensDetails{ReasoningTokens: u.ReasoningTokens},
		TotalTokens:         u.InputTokens + u.OutputTokens,
	}
}

func (e *enc) serverUsage(u *Usage) {
	o := e.Object(nil)
	o.Int("input_tokens", u.InputTokens)
	o.Int("output_tokens", u.OutputTokens)
	o.Int("total_tokens", u.TotalTokens)
	if (u.InputTokensDetails != InputTokensDetails{}) && o.Name("input_tokens_details") {
		d := e.Object(nil)
		d.OptInt("cached_tokens", u.InputTokensDetails.CachedTokens)
		d.OptInt("cache_write_tokens", u.InputTokensDetails.CacheWriteTokens)
		d.End()
	}
	if (u.OutputTokensDetails != OutputTokensDetails{}) && o.Name("output_tokens_details") {
		d := e.Object(nil)
		d.OptInt("reasoning_tokens", u.OutputTokensDetails.ReasoningTokens)
		d.End()
	}
	o.End()
}

// EncodeError returns an OpenAI error reply: the HTTP status implied by
// fantasy.KindOf, a header holding Retry-After when err says how long to
// wait, and the body. The message and param of a *fantasy.Error are kept only
// for a kind about the client's own request (an invalid request, a context
// overflow, a content filter or rejected reasoning), and its code only
// when a Responses client reads that kind from it, or when it is an
// ErrInvalidRequest code of this API that names no other kind; otherwise the
// code is the API's own for the kind, so an error of any upstream keeps its
// kind. Any other error text (account and upstream details, dial addresses,
// URLs with credentials, causes) stays inside the gateway.
func EncodeError(err error) (status int, header http.Header, body []byte) {
	d, status := serverError(err)
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, 128+len(d.Message))}}
	o := e.Object(nil)
	if o.Name("error") {
		eo := e.Object(nil)
		eo.StrAlways("message", d.Message)
		eo.StrAlways("type", d.Type)
		eo.StrAlways("code", d.Code)
		eo.Str("param", d.Param)
		eo.End()
	}
	o.End()
	return status, servercodec.ErrorHeader(err), e.B
}

// serverError maps err to the wire error and its HTTP status. The code is
// what the client's own classification reads, so each kind it knows has
// the code it looks for; invalid_request_error and canceled are not ones
// it maps, so a stream that fails with them is read as an unknown error
// (an HTTP status still tells the kinds apart).
func serverError(err error) (ErrorBody, int) {
	kind := fantasy.KindOf(err)
	body := ErrorBody{}
	if fe := wire.OuterError(err); wire.Public(kind, fe) {
		body.Message, body.Param = fe.Message, fe.Param
		// Another API's code (ValidationException) means nothing to a
		// Responses client, which reads the kind from the code. This
		// API's own unlisted codes of an invalid request
		// (unsupported_parameter) say more than the canonical one.
		if k, ok := codeKind(fe.Code); ok && k == kind || !ok && fe.API == API && kind == fantasy.ErrInvalidRequest {
			body.Code = fe.Code
		}
	}
	code := "server_error"
	status := 500
	body.Type = "server_error"
	switch kind {
	case fantasy.ErrAuth:
		status, body.Type, code = 401, "invalid_request_error", "invalid_api_key"
	case fantasy.ErrRateLimit:
		status, body.Type, code = 429, "rate_limit_exceeded", "rate_limit_exceeded"
	case fantasy.ErrQuota:
		status, body.Type, code = 429, "insufficient_quota", "insufficient_quota"
	case fantasy.ErrOverloaded:
		status, body.Type, code = 503, "server_error", "server_is_overloaded"
	case fantasy.ErrTransient:
		status, body.Type, code = 500, "server_error", "server_error"
	case fantasy.ErrContextOverflow:
		status, body.Type, code = 400, "invalid_request_error", "context_length_exceeded"
	case fantasy.ErrInvalidRequest:
		status, body.Type, code = 400, "invalid_request_error", "invalid_request_error"
	case fantasy.ErrNotFound:
		status, body.Type, code = 404, "invalid_request_error", "not_found_error"
	case fantasy.ErrContentFilter:
		status, body.Type, code = 400, "invalid_request_error", "content_filter"
	case fantasy.ErrReasoningRejected:
		status, body.Type, code = 400, "invalid_request_error", "invalid_encrypted_content"
	case fantasy.ErrCanceled:
		status, body.Type, code = 499, "canceled", "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		// A deadline is a gateway timeout: a server-side failure the API
		// reports as server_error, the code the client's table maps.
		status, body.Type, code = 504, "server_error", "server_error"
	}
	if body.Code == "" {
		body.Code = code
	}
	if body.Message == "" {
		switch {
		case kind == fantasy.ErrContextOverflow:
			body.Message = "prompt is too long"
		case kind == fantasy.ErrReasoningRejected:
			body.Message = "encrypted content could not be verified"
		case status == 499:
			body.Message = "request canceled"
		case status == 504:
			body.Message = "upstream request timed out"
		case kind == fantasy.ErrUnknown || kind == fantasy.ErrTransient:
			body.Message = "upstream request failed"
		default:
			// Describe the kind, not the wire type: several kinds share
			// invalid_request_error.
			body.Message = strings.ReplaceAll(kind.String(), "_", " ") + " error"
		}
	}
	return body, status
}
