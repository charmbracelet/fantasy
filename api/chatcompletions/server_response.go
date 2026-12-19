package chatcompletions

import (
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/servercodec"
)

// EncodeResponse encodes a collected fantasy response as one OpenAI
// chat.completion JSON object. Provider-only parts have no portable response
// representation and are omitted. An Invalid tool call retains its partial
// arguments and forces finish_reason:length.
func EncodeResponse(resp *fantasy.Response) ([]byte, error) {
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
	o.StrAlways("id", servercodec.NewID("chatcmpl-", resp.Info.ID, false))
	o.Str("object", "chat.completion")
	o.Str("model", resp.Info.Model)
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
	if !resp.Usage.IsZero() && o.Name("usage") {
		u := serverUsage(resp.Usage)
		e.serverUsage(&u)
	}
	o.End()
	return e.B, e.Err
}

// EncodeError returns an OpenAI error response and the HTTP status implied by
// fantasy.KindOf. It preserves message, code and param from a fantasy.Error.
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
