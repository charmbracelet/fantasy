package messages

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"strings"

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
}

// EncodeResponse encodes a collected fantasy response as one Messages reply:
// an assistant message holding text, thinking (with its signature),
// redacted thinking and tool calls. A provider part made by this API is
// written back as the block it came from; one from another API has no
// Messages shape and is left out, as is a reasoning part another API made
// (its signature would not verify here) or unsigned thinking, which the API
// rejects. Parts that carry nothing write no block, as in a stream: an
// empty text part, a tool call without its call, a provider block that is
// not a JSON object.
//
// A tool call marked Invalid was cut off. It stops the reply with
// max_tokens and its input is sent as it was when the partial text is still
// JSON, or else as an empty object: a whole reply cannot carry text that
// is not JSON, so the partial arguments of a cut call are lost here. The
// stream encoder keeps them.
func EncodeResponse(resp *fantasy.Response, opts EncodeOptions) ([]byte, error) {
	if resp == nil {
		return nil, invalid("response", "response must not be nil")
	}
	r := serverReply(resp, opts)
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, 256)}}
	e.reply(&r)
	if e.Err != nil {
		return nil, e.Err // the bytes so far are not JSON
	}
	return e.B, nil
}

// serverReply is resp as the wire reply.
func serverReply(resp *fantasy.Response, opts EncodeOptions) Response {
	r := Response{ID: servercodec.NewID("msg_", cmp.Or(opts.ID, resp.Info.ID), false), Type: "message", Role: "assistant", Model: cmp.Or(opts.Model, resp.Info.Model), Usage: serverUsage(resp.Usage)}
	r.StopReason = serverStop(resp.Finish, resp.Info.FinishRaw)
	for i := range resp.Message.Parts {
		b, ok, cut := replyBlock(&resp.Message.Parts[i])
		if ok {
			r.Content = append(r.Content, b)
		}
		if cut {
			r.StopReason = "max_tokens"
		}
	}
	return r
}

// replyBlock is part p as a whole-reply block; ok is false for a part with
// no block to write, and cut reports a tool call that was cut off. The
// rules are the client converter's (appendPart, reasoningBlock).
func replyBlock(p *fantasy.Part) (b ContentBlock, ok, cut bool) {
	switch p.Kind {
	case fantasy.PartText:
		if p.Text == "" {
			return b, false, false // the API rejects an empty text block
		}
		b = ContentBlock{Type: BlockText, Text: p.Text}
		if cites := citationsOf(p); len(cites) > 0 {
			b.Extra = map[string]jsontext.Value{"citations": cites}
		}
	case fantasy.PartReasoning:
		// Signed thinking is accepted across Claude models; any other
		// producer's is not this API's to replay.
		if r := p.Reasoning; r != nil && r.From(API, "") {
			switch {
			case len(r.Encrypted) > 0:
				b = ContentBlock{Type: BlockRedactedThinking, Data: string(r.Encrypted)}
			case len(r.Signature) > 0:
				b = ContentBlock{Type: BlockThinking, Thinking: r.Text, Signature: string(r.Signature)}
			}
		}
	case fantasy.PartToolCall:
		c := p.ToolCall
		switch {
		case c == nil:
		case c.Invalid:
			// The partial arguments as the model sent them, when that is
			// still JSON; the client reports the call as cut either way.
			b, cut = ContentBlock{Type: BlockToolUse, ID: c.ID, Name: c.Name, Input: jsontext.Value("{}")}, true
			if raw, err := jsontext.AppendUnquote(nil, c.Input); err == nil && jsontext.Value(raw).IsValid() {
				b.Input = raw
			}
		default:
			b = ContentBlock{Type: BlockToolUse, ID: c.ID, Name: c.Name, Input: c.Input}
		}
	case fantasy.PartProvider:
		if v := p.Provider; v != nil && v.From(API, "") && servercodec.IsObject(v.Data) {
			b = ContentBlock{Type: v.Type, Raw: v.Data}
		}
	}
	if b.Type == "" && len(b.Raw) == 0 {
		return b, false, false // nothing was built: a block without a type
	}
	return b, true, cut
}

// citationsOf is the citation array of a text part's annotations that this
// API made, each as it was sent.
func citationsOf(p *fantasy.Part) jsontext.Value {
	var out []byte
	for i := range p.Annotations {
		a := &p.Annotations[i]
		if !a.From(API, "") || !servercodec.IsObject(a.Raw) {
			continue
		}
		if len(out) > 0 {
			out = append(out, ',')
		}
		out = append(out, a.Raw...)
	}
	if len(out) == 0 {
		return nil
	}
	return append(append(append(make([]byte, 0, len(out)+2), '['), out...), ']')
}

// serverUsage is u as the wire counts them: input excludes the cache reads
// and writes, which fantasy folds into it.
func serverUsage(u fantasy.Usage) Usage {
	return Usage{
		InputTokens:              max(u.InputTokens-u.CacheReadTokens-u.CacheWriteTokens, 0),
		CacheCreationInputTokens: u.CacheWriteTokens,
		CacheReadInputTokens:     u.CacheReadTokens,
		OutputTokens:             u.OutputTokens,
	}
}

// serverStop is the stop reason for a finish. The API's own reason is kept
// when it maps to the same finish, or the finish is unset or unknown, so a
// reason this version does not know survives a gateway. A FinishUnknown with
// no reason of its own is "unknown": the API has no such stop reason, but any
// it does have would report the turn as something it was not, and clients
// read one they do not know back as FinishUnknown.
func serverStop(finish fantasy.FinishReason, raw string) string {
	if raw != "" && (finish <= fantasy.FinishUnknown || finishReason(raw) == finish) {
		return raw
	}
	switch finish {
	case fantasy.FinishLength:
		return "max_tokens"
	case fantasy.FinishToolCalls:
		return "tool_use"
	case fantasy.FinishContentFilter:
		return "refusal"
	case fantasy.FinishUnknown:
		return "unknown"
	}
	return "end_turn"
}

// reply writes a whole reply. A missing stop reason and stop sequence are
// null, as the API sends them.
func (e *enc) reply(r *Response) {
	o := e.Object(nil)
	o.StrAlways("id", r.ID)
	o.StrAlways("type", "message")
	o.StrAlways("role", "assistant")
	o.StrAlways("model", r.Model)
	if o.Name("content") {
		e.content(r.Content)
	}
	if o.Name("stop_reason") {
		if r.StopReason == "" {
			e.B = append(e.B, "null"...)
		} else {
			e.B = jsonw.AppendQuote(e.B, r.StopReason)
		}
	}
	if o.Name("stop_sequence") {
		e.B = append(e.B, "null"...)
	}
	if o.Name("usage") {
		e.usage(&r.Usage, true)
	}
	o.End()
}

// usage writes the wire counts; fixed is false for a usage that carries
// only output tokens.
func (e *enc) usage(u *Usage, fixed bool) {
	o := e.Object(nil)
	if fixed {
		o.Int("input_tokens", u.InputTokens)
		o.Int("cache_creation_input_tokens", u.CacheCreationInputTokens)
		o.Int("cache_read_input_tokens", u.CacheReadInputTokens)
	}
	o.Int("output_tokens", u.OutputTokens)
	o.End()
}

// EncodeError returns an Anthropic error reply: the HTTP status implied by
// fantasy.KindOf, a header holding Retry-After when err says how long to
// wait, and the body. The message of a *fantasy.Error is kept only for a
// kind about the client's own request (an invalid request, a context
// overflow, a content filter or rejected reasoning); any other error text
// (account and upstream details, dial addresses, URLs with credentials)
// stays inside the gateway. Anthropic's error body has no
// param or code member, so those are not written; the request id is.
//
// Statuses the API documents: 400 invalid_request_error (also a prompt too
// long, a blocked request and a rejected thinking signature, which the
// message tells apart), 400 billing_error, 401 authentication_error,
// 404 not_found_error, 408 timeout_error, 429 rate_limit_error, 500
// api_error and 529 overloaded_error. A 502 or 503 from an upstream is a
// transient failure and goes out as 500 api_error. The upstream status
// tells apart two failures the kind folds: 403 permission_error from a bad
// key (401), and 413 request_too_large, a body over the size limit, from a
// prompt too long (400). A canceled request is 499, which the API does not
// document, since its client is gone; it carries the timeout's type, the
// closest one it names, so the client classifies it instead of reading an
// unknown type.
func EncodeError(err error) (status int, header http.Header, body []byte) {
	d, status := serverError(err)
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, 128+len(d.Message))}}
	o := e.Object(nil)
	o.StrAlways("type", "error")
	if o.Name("error") {
		eo := e.Object(nil)
		eo.StrAlways("type", d.Type)
		eo.StrAlways("message", d.Message)
		eo.End()
	}
	if id := requestIDOf(err); id != "" {
		o.StrAlways("request_id", id)
	}
	o.End()
	return status, servercodec.ErrorHeader(err), e.B
}

// serverError maps err to the wire error and its HTTP status.
func serverError(err error) (ErrorDetail, int) {
	kind := fantasy.KindOf(err)
	d := ErrorDetail{}
	fe := wire.OuterError(err)
	d.Message = wire.PublicMessage(kind, fe)
	var status int
	status, d.Type = 500, "api_error"
	switch kind {
	case fantasy.ErrAuth:
		status, d.Type = 401, "authentication_error"
	case fantasy.ErrRateLimit:
		status, d.Type = 429, "rate_limit_error"
	case fantasy.ErrQuota:
		status, d.Type = 400, "billing_error"
	case fantasy.ErrOverloaded:
		status, d.Type = 529, "overloaded_error"
	case fantasy.ErrNotFound:
		status, d.Type = 404, "not_found_error"
	case fantasy.ErrInvalidRequest, fantasy.ErrContextOverflow, fantasy.ErrContentFilter, fantasy.ErrReasoningRejected:
		status, d.Type = 400, "invalid_request_error"
	case fantasy.ErrCanceled:
		status, d.Type = 499, "timeout_error"
	}
	if fe != nil {
		switch fe.Status {
		case 403:
			status, d.Type = 403, "permission_error"
		case 413:
			status, d.Type = 413, "request_too_large"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		status, d.Type = 408, "timeout_error"
	}
	if d.Message == "" {
		switch {
		case status == 413:
			d.Message = "request is too large" // the body, not the prompt
		case kind == fantasy.ErrContextOverflow:
			d.Message = "prompt is too long" // what the client classifies by
		case kind == fantasy.ErrReasoningRejected:
			d.Message = "thinking signature is invalid or the thinking block was modified"
		case status == 499:
			d.Message = "request canceled"
		case status == 408:
			d.Message = "upstream request timed out"
		case kind == fantasy.ErrUnknown || kind == fantasy.ErrTransient:
			d.Message = "upstream request failed"
		default:
			d.Message = strings.ReplaceAll(d.Type, "_", " ")
		}
	}
	return d, status
}

func requestIDOf(err error) string {
	if fe := wire.OuterError(err); fe != nil {
		return fe.RequestID
	}
	return ""
}
