package chatcompletions

import (
	"cmp"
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

// EncodeResponse encodes a collected fantasy response as one OpenAI
// chat.completion JSON object, with created set to the current Unix time.
// Provider-only parts have no portable response representation and are
// omitted. An Invalid tool call retains its partial arguments and forces
// finish_reason:length.
func EncodeResponse(resp *fantasy.Response) ([]byte, error) {
	return EncodeResponseWith(resp, StreamOptions{})
}

// EncodeResponseWith is EncodeResponse with server options, which mean what
// they do for a stream: ID and Model replace the response's own, Created sets
// its created timestamp (zero means now), and UsageExtra, or the result of
// UsageExtraFunc when set, writes extra members into the usage object.
func EncodeResponseWith(resp *fantasy.Response, opts StreamOptions) ([]byte, error) {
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
	extra := opts.UsageExtra
	if opts.UsageExtraFunc != nil {
		extra = opts.UsageExtraFunc(resp.Usage)
	}
	if (!resp.Usage.IsZero() || len(extra) > 0) && o.Name("usage") {
		u := serverUsage(resp.Usage)
		u.Extra = extra
		e.serverUsage(&u)
	}
	o.End()
	return e.B, e.Err
}

// EncodeError returns an OpenAI error response and the HTTP status implied by
// fantasy.KindOf. It preserves code and param from a fantasy.Error, and its
// message only for a kind about the client's own request
// (wire.PublicMessage); other messages may name the gateway's account or
// upstream and are replaced by a generic one.
func EncodeError(err error) (body []byte, status int, err2 error) {
	wire, status := serverError(err)
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, 128+len(wire.Message))}}
	o := e.Object(nil)
	if o.Name("error") {
		e.serverError(wire)
	}
	o.End()
	return e.B, status, e.Err
}
