package chatcompletions

import (
	"cmp"
	"encoding/json/jsontext"
	"net/http"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/servercodec"
)

// serverCreated returns created, or the current unix time when it is zero.
func serverCreated(created int64) int64 {
	if created == 0 {
		return time.Now().Unix()
	}
	return created
}

// EncodeOptions configures the server-side encoders, EncodeResponse and
// NewStreamEncoder. The zero value reports what the response does.
type EncodeOptions struct {
	// ID is the reply's id; empty means the response's own, or a generated
	// one when it has none.
	ID string
	// Model is the model the reply names; empty means the response's own.
	// Set it so a gateway does not leak its upstream's model name.
	Model string
	// Created is the unix-second created timestamp; 0 means now. A stream
	// stamps it once and repeats it on every chunk.
	Created int64
	// Usage says where a stream reports usage. A whole reply always carries
	// what usage the response has.
	Usage UsageMode
	// UsageExtra, when set, returns extra members for the usage object,
	// computed from the final usage: a cost, a remaining balance. A key
	// replaces the modeled member of the same name (cost included); a nil or
	// empty value deletes it. A value that is not JSON fails the encoding; a
	// stream's EventFinish then returns the error with the stream still open,
	// for Fail to end.
	UsageExtra func(fantasy.Usage) map[string]jsontext.Value
}

// UsageMode says where a stream reports usage.
type UsageMode uint8

const (
	// UsageOmit reports none, as OpenAI does unless the request asks
	// (Decoded.IncludeUsage).
	UsageOmit UsageMode = iota
	// UsageTrailing writes OpenAI's trailing chunk, with choices:[], after
	// the finish chunk.
	UsageTrailing
	// UsageOnFinish puts the usage on the finish chunk itself, with no
	// trailing chunk.
	UsageOnFinish
)

// usage is u on the wire, with the extra members opts computes from it.
func (o *EncodeOptions) usage(u fantasy.Usage) Usage {
	w := serverUsage(u)
	if o.UsageExtra != nil {
		w.Extra = o.UsageExtra(u)
	}
	return w
}

// EncodeResponse encodes a collected fantasy response as one OpenAI
// chat.completion JSON object. Provider-only parts have no portable response
// representation and are omitted. An Invalid tool call retains its partial
// arguments and forces finish_reason:length.
func EncodeResponse(resp *fantasy.Response, opts EncodeOptions) ([]byte, error) {
	if resp == nil {
		return nil, invalid("response", "response must not be nil")
	}
	var text, reasoning strings.Builder
	var calls []ToolCall
	truncated := false
	for i := range resp.Message.Parts {
		p := &resp.Message.Parts[i]
		switch p.Kind {
		case fantasy.PartText:
			text.WriteString(p.Text)
		case fantasy.PartReasoning:
			if p.Reasoning != nil {
				if reasoning.Len() > 0 {
					reasoning.WriteByte('\n')
				}
				reasoning.WriteString(p.Reasoning.Text)
			}
		case fantasy.PartToolCall:
			if p.ToolCall != nil {
				calls = append(calls, ToolCall{ID: p.ToolCall.ID, Type: "function", Function: FunctionCall{Name: p.ToolCall.Name, Arguments: wireArguments(p.ToolCall)}})
				truncated = truncated || p.ToolCall.Invalid
			}
		}
	}
	finish := serverFinish(resp.Finish)
	if truncated {
		finish = "length"
	}
	message := Message{Role: RoleAssistant, Content: TextContent(text.String()), ReasoningContent: reasoning.String(), ToolCalls: calls}
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, 256+text.Len()+reasoning.Len())}}
	o := e.Object(nil)
	o.StrAlways("id", servercodec.NewID("chatcmpl-", cmp.Or(opts.ID, resp.Info.ID), false))
	o.Str("object", "chat.completion")
	o.Int("created", serverCreated(opts.Created))
	o.Str("model", cmp.Or(opts.Model, resp.Info.Model))
	if o.Name("choices") {
		e.List(1, func(int) {
			co := e.Object(nil)
			co.Int("index", 0)
			if co.Name("message") {
				e.message(&message)
			}
			co.Str("finish_reason", finish)
			co.End()
		})
	}
	if u := opts.usage(resp.Usage); (!resp.Usage.IsZero() || len(u.Extra) > 0) && o.Name("usage") {
		e.serverUsage(&u)
	}
	o.End()
	if e.Err != nil {
		return nil, e.Err // the bytes so far are not JSON
	}
	return e.B, nil
}

// EncodeError returns an OpenAI error response: the HTTP status implied by
// fantasy.KindOf, a header holding Retry-After when err says how long to
// wait, and the body. It keeps the message, code and param of a fantasy.Error
// only for a kind about the client's own request (an invalid request, a
// context overflow, a content filter or rejected reasoning); others may name
// the gateway's account or upstream and are replaced by a generic one.
func EncodeError(err error) (status int, header http.Header, body []byte) {
	wire, status := serverError(err)
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, 128+len(wire.Message))}}
	o := e.Object(nil)
	if o.Name("error") {
		e.serverError(wire)
	}
	o.End()
	return status, servercodec.ErrorHeader(err), e.B
}
