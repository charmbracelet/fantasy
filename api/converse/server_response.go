package converse

import (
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
// NewStreamEncoder, as in every api package. A Converse reply names neither
// its id nor its model (the id is AWS's X-Amzn-Requestid header, the
// server's to set), so both are ignored here.
type EncodeOptions struct {
	ID    string
	Model string
}

// EncodeResponse encodes a collected fantasy response as one Converse reply:
// an output message holding text, signed or redacted reasoning and tool
// calls. A provider part has no Converse output shape and is left out, and
// so is reasoning another API made (its signature would not verify here) or
// unsigned reasoning, which the API rejects. Parts that carry nothing write
// no block: an empty text part, a tool call without its call.
//
// A tool call marked Invalid was cut off: the reply stops on max_tokens, its
// input is sent as it was when the partial text is still JSON, or else as an
// empty object: a whole reply cannot carry text that is not JSON, so the
// partial arguments of a cut call are lost here. The stream encoder keeps
// them.
func EncodeResponse(resp *fantasy.Response, _ EncodeOptions) ([]byte, error) {
	if resp == nil {
		return nil, invalid("response", "response must not be nil")
	}
	var blocks, cutBlocks []ContentBlock
	for i := range resp.Message.Parts {
		p := &resp.Message.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			if p.Text != "" {
				blocks = append(blocks, ContentBlock{Text: p.Text})
			}
		case fantasy.PartReasoning:
			if r := p.Reasoning; r != nil && r.From(API, "") {
				switch {
				case len(r.Encrypted) > 0:
					blocks = append(blocks, ContentBlock{ReasoningContent: &ReasoningContentBlock{RedactedContent: r.Encrypted}})
				case len(r.Signature) > 0:
					blocks = append(blocks, ContentBlock{ReasoningContent: &ReasoningContentBlock{ReasoningText: &ReasoningText{Text: r.Text, Signature: string(r.Signature)}}})
				}
			}
		case fantasy.PartToolCall:
			c := p.ToolCall
			if c == nil {
				continue
			}
			id := servercodec.NewID("tooluse_", c.ID, false)
			input := c.Input
			if c.Invalid {
				input = jsontext.Value("{}")
				if raw, err := jsontext.AppendUnquote(nil, c.Input); err == nil && jsontext.Value(raw).IsValid() {
					input = raw
				}
				cutBlocks = append(cutBlocks, ContentBlock{ToolUse: &ToolUseBlock{ToolUseID: id, Name: c.Name, Input: input}})
				continue
			}
			if len(input) == 0 || !input.IsValid() {
				input = jsontext.Value("{}")
			}
			blocks = append(blocks, ContentBlock{ToolUse: &ToolUseBlock{ToolUseID: id, Name: c.Name, Input: input}})
		}
	}
	stop := serverStop(resp.Finish, resp.Info.FinishRaw)
	if len(cutBlocks) > 0 {
		blocks = append(blocks, cutBlocks...)
		stop = StopMaxTokens
	}
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, 256)}}
	o := e.Object(nil)
	if o.Name("output") {
		oo := e.Object(nil)
		if oo.Name("message") {
			mo := e.Object(nil)
			mo.StrAlways("role", RoleAssistant)
			if mo.Name("content") {
				e.List(len(blocks), func(i int) { e.block(&blocks[i]) })
			}
			mo.End()
		}
		oo.End()
	}
	o.StrAlways("stopReason", stop)
	if o.Name("usage") {
		e.serverUsage(resp.Usage)
	}
	o.End()
	if e.Err != nil {
		return nil, e.Err // the bytes so far are not JSON
	}
	return e.B, nil
}

// serverErr is the AWS error body: {"message", "__type"}.
type serverErr struct {
	Message string
	Type    string
}

// EncodeError returns a Converse error reply: the HTTP status implied by
// fantasy.KindOf, a header holding Retry-After when err says how long to
// wait, and the body. The message of a *fantasy.Error is kept only for a
// kind about the client's own request (an invalid request, a context
// overflow, a content filter or rejected reasoning); any other error text
// (ARNs, account and upstream details, dial addresses, URLs with
// credentials, causes) stays inside the gateway. The AWS exception in
// __type is the one the Bedrock adapter classifies back to the same kind
// where one exists.
//
// The envelope is shaped so that the Bedrock client reads the error back as
// it went in where the wire has a name for it:
//
//   - A canceled request goes out as OperationCanceledException (499) and
//     reads back as ErrCanceled, which is never retried: cancellation is the
//     caller's decision, not a failure a retry could fix.
//
// Known losses:
//
//   - A deadline (context.DeadlineExceeded) goes out as ModelTimeoutException
//     (408): it is the upstream request that timed out, not the caller
//     canceling. It reads back as ErrTransient, which a client may retry.
//   - ErrUnknown goes out as internalServerException (500) and reads back as
//     ErrTransient: the envelope has no name for a failure of no known kind.
//   - A content filter or a rejected reasoning signature goes out as
//     ValidationException (400) and reads back as ErrInvalidRequest: Bedrock
//     names no exception for them. A context overflow reads back as itself
//     only when the message carries the API's own words for it.
func EncodeError(err error) (status int, header http.Header, body []byte) {
	d, status := serverError(err)
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, 128+len(d.Message))}}
	o := e.Object(nil)
	o.StrAlways("message", d.Message)
	o.StrAlways("__type", d.Type)
	o.End()
	return status, servercodec.ErrorHeader(err), e.B
}

// serverError maps err to the AWS exception body and HTTP status.
func serverError(err error) (serverErr, int) {
	kind := fantasy.KindOf(err)
	d := serverErr{}
	d.Message = wire.PublicMessage(kind, wire.OuterError(err))
	status := 500
	d.Type = "internalServerException"
	switch kind {
	case fantasy.ErrAuth:
		status, d.Type = 403, "AccessDeniedException"
	case fantasy.ErrRateLimit:
		status, d.Type = 429, "ThrottlingException"
	case fantasy.ErrQuota:
		status, d.Type = 429, "ServiceQuotaExceededException"
	case fantasy.ErrOverloaded:
		status, d.Type = 503, "ServiceUnavailableException"
	case fantasy.ErrTransient:
		status, d.Type = 500, "ModelStreamErrorException"
	case fantasy.ErrContextOverflow, fantasy.ErrInvalidRequest, fantasy.ErrContentFilter, fantasy.ErrReasoningRejected:
		status, d.Type = 400, "ValidationException"
	case fantasy.ErrNotFound:
		status, d.Type = 404, "ResourceNotFoundException"
	case fantasy.ErrCanceled:
		// Its own name, not ModelTimeoutException: the Bedrock classifier
		// reads a timeout back as retryable, and a canceled request must
		// not be retried.
		status, d.Type = 499, "OperationCanceledException"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		status, d.Type = 408, "ModelTimeoutException"
	}
	if d.Message == "" {
		switch {
		case kind == fantasy.ErrContextOverflow:
			d.Message = "prompt is too long"
		case kind == fantasy.ErrReasoningRejected:
			d.Message = "reasoning signature is invalid or the thinking block was modified"
		case status == 499:
			d.Message = "request canceled"
		case status == 408:
			d.Message = "upstream request timed out"
		case kind == fantasy.ErrUnknown || kind == fantasy.ErrTransient:
			d.Message = "upstream request failed"
		default:
			d.Message = strings.ReplaceAll(kind.String(), "_", " ") + " error"
		}
	}
	return d, status
}

// serverUsage writes the wire counters: input excludes the cache reads and
// writes, which fantasy folds into it, and total includes both.
func (e *enc) serverUsage(u fantasy.Usage) {
	o := e.Object(nil)
	in := max(u.InputTokens-u.CacheReadTokens-u.CacheWriteTokens, 0)
	o.Int("inputTokens", in)
	o.Int("outputTokens", u.OutputTokens)
	o.Int("totalTokens", in+u.CacheReadTokens+u.CacheWriteTokens+u.OutputTokens)
	o.OptInt("cacheReadInputTokens", u.CacheReadTokens)
	o.OptInt("cacheWriteInputTokens", u.CacheWriteTokens)
	o.End()
}

// serverStop is the stopReason for a finish. The API's own reason is kept
// when it maps to the same finish, or the finish is unset or unknown, so a
// reason this version does not know survives a gateway.
func serverStop(finish fantasy.FinishReason, raw string) string {
	if raw != "" && (finish <= fantasy.FinishUnknown || finishReason(raw) == finish) {
		return raw
	}
	switch finish {
	case fantasy.FinishLength:
		return StopMaxTokens
	case fantasy.FinishToolCalls:
		return StopToolUse
	case fantasy.FinishContentFilter:
		return StopContentFiltered
	case fantasy.FinishStop:
		return StopEndTurn
	}
	return StopMalformedModelOutput
}
