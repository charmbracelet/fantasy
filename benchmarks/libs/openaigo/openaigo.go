// Package openaigo adapts openai-go v3: Chat Completions and Responses.
package openaigo

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

func client(base string, hc *http.Client) openai.Client {
	return openai.NewClient(option.WithBaseURL(base+"/v1"), option.WithAPIKey("x"), option.WithHTTPClient(hc), option.WithMaxRetries(0))
}

func schema(raw string) map[string]any {
	var s map[string]any
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		panic(err)
	}
	return s
}

// Chat is openai-go's Chat Completions client.
func Chat() libs.Lib {
	return libs.Lib{Name: "openai-go v3 chat", API: bf.ChatCompletions, Role: libs.RoleSDK, New: func(base string, hc *http.Client) libs.Client {
		return chat{client(base, hc)}
	}}
}

type chat struct{ c openai.Client }

func (chat) Tools(tools []bf.Tool) any {
	out := make([]openai.ChatCompletionToolUnionParam, 0, len(tools))
	for _, t := range tools {
		out = append(out, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{Name: t.Name, Description: openai.String(t.Description), Parameters: schema(t.Schema)}))
	}
	return out
}

func (chat) Build(c *bf.Conv, tools any) any {
	p := openai.ChatCompletionNewParams{
		Model:         c.Model,
		MaxTokens:     openai.Int(int64(c.MaxTokens)),
		StreamOptions: openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)},
		Tools:         tools.([]openai.ChatCompletionToolUnionParam),
	}
	if c.System != "" {
		p.Messages = append(p.Messages, openai.SystemMessage(c.System))
	}
	for _, m := range c.Messages {
		switch m.Role {
		case "user":
			p.Messages = append(p.Messages, openai.UserMessage(m.Text))
		case "assistant":
			a := &openai.ChatCompletionAssistantMessageParam{}
			if m.Text != "" {
				a.Content.OfString = openai.String(m.Text)
			}
			for _, tc := range m.Calls {
				a.ToolCalls = append(a.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
					ID: tc.ID, Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{Name: tc.Name, Arguments: tc.Args},
				}})
			}
			p.Messages = append(p.Messages, openai.ChatCompletionMessageParamUnion{OfAssistant: a})
		case "tool":
			p.Messages = append(p.Messages, openai.ToolMessage(m.Result.Text, m.Result.CallID))
		}
	}
	if len(p.Tools) > 0 {
		p.ToolChoice.OfAuto = openai.String("auto")
	}
	return p
}

// Send reads chunks by hand. reasoning_content is not modeled, so it comes
// from the delta's extra fields, decoded with encoding/json as a user of
// the SDK would have to.
func (c chat) Send(ctx context.Context, req any, first func()) (bf.Result, error) {
	s := c.c.Chat.Completions.NewStreaming(ctx, req.(openai.ChatCompletionNewParams))
	defer s.Close()
	f := libs.Once{F: first}
	var text, reasoning strings.Builder
	var calls []bf.Call
	var args []strings.Builder
	for s.Next() {
		for _, ch := range s.Current().Choices {
			d := ch.Delta
			if d.Content != "" {
				f.Do()
				text.WriteString(d.Content)
			}
			if rf, ok := d.JSON.ExtraFields["reasoning_content"]; ok {
				var r string
				if err := json.Unmarshal([]byte(rf.Raw()), &r); err == nil && r != "" {
					f.Do()
					reasoning.WriteString(r)
				}
			}
			for _, tc := range d.ToolCalls {
				for int(tc.Index) >= len(calls) {
					calls = append(calls, bf.Call{})
					args = append(args, strings.Builder{})
				}
				if tc.ID != "" {
					calls[tc.Index].ID = tc.ID
				}
				if tc.Function.Name != "" {
					calls[tc.Index].Name = tc.Function.Name
				}
				args[tc.Index].WriteString(tc.Function.Arguments)
			}
		}
	}
	if err := s.Err(); err != nil {
		return bf.Result{}, err
	}
	for i := range calls {
		calls[i].Args = args[i].String()
	}
	return bf.Result{Text: text.String(), Reasoning: reasoning.String(), Calls: calls}, nil
}

// Responses is openai-go's Responses client.
func Responses() libs.Lib {
	return libs.Lib{Name: "openai-go v3 responses", API: bf.Responses, Role: libs.RoleSDK, New: func(base string, hc *http.Client) libs.Client {
		return resp{client(base, hc)}
	}}
}

type resp struct{ c openai.Client }

func (resp) Tools(tools []bf.Tool) any {
	out := make([]responses.ToolUnionParam, 0, len(tools))
	for _, t := range tools {
		tp := responses.ToolParamOfFunction(t.Name, schema(t.Schema), false)
		tp.OfFunction.Description = openai.String(t.Description)
		tp.OfFunction.Strict = param.Opt[bool]{} // omitted, as fantasy sends it
		out = append(out, tp)
	}
	return out
}

func (resp) Build(c *bf.Conv, tools any) any {
	p := responses.ResponseNewParams{
		Model:           c.Model,
		MaxOutputTokens: openai.Int(int64(c.MaxTokens)),
		Tools:           tools.([]responses.ToolUnionParam),
	}
	if c.System != "" {
		p.Instructions = openai.String(c.System)
	}
	items := make(responses.ResponseInputParam, 0, len(c.Messages)*2)
	for _, m := range c.Messages {
		switch m.Role {
		case "user":
			items = append(items, responses.ResponseInputItemParamOfMessage(m.Text, responses.EasyInputMessageRoleUser))
		case "assistant":
			if m.Text != "" {
				items = append(items, responses.ResponseInputItemParamOfMessage(m.Text, responses.EasyInputMessageRoleAssistant))
			}
			for _, tc := range m.Calls {
				items = append(items, responses.ResponseInputItemParamOfFunctionCall(tc.Args, tc.ID, tc.Name))
			}
		case "tool":
			it := responses.ResponseInputItemParamOfFunctionCallOutput(m.Result.Text)
			it.OfFunctionCallOutput.CallID = openai.String(m.Result.CallID)
			items = append(items, it)
		}
	}
	p.Input.OfInputItemList = items
	// Match what fantasy sends: no server-side storage, explicit auto.
	p.Store = openai.Bool(false)
	if len(p.Tools) > 0 {
		p.ToolChoice.OfToolChoiceMode = param.NewOpt(responses.ToolChoiceOptionsAuto)
	}
	return p
}

// Send reads events by hand.
func (c resp) Send(ctx context.Context, req any, first func()) (bf.Result, error) {
	s := c.c.Responses.NewStreaming(ctx, req.(responses.ResponseNewParams))
	defer s.Close()
	f := libs.Once{F: first}
	var text, reasoning strings.Builder
	var calls []bf.Call
	var args []strings.Builder
	for s.Next() {
		ev := s.Current()
		switch ev.Type {
		case "response.output_text.delta":
			f.Do()
			text.WriteString(ev.Delta)
		case "response.reasoning_summary_text.delta":
			f.Do()
			reasoning.WriteString(ev.Delta)
		case "response.output_item.added":
			if ev.Item.Type == "function_call" {
				calls = append(calls, bf.Call{ID: ev.Item.CallID, Name: ev.Item.Name})
				args = append(args, strings.Builder{})
			}
		case "response.function_call_arguments.delta":
			if len(args) > 0 {
				args[len(args)-1].WriteString(ev.Delta)
			}
		}
	}
	if err := s.Err(); err != nil {
		return bf.Result{}, err
	}
	for i := range calls {
		calls[i].Args = args[i].String()
	}
	return bf.Result{Text: text.String(), Reasoning: reasoning.String(), Calls: calls}, nil
}
