package libs

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"

	"charm.land/fantasy/v2/benchmarks/fixture"
)

type oaiClient struct{ c openai.Client }

func newOpenAI(base string, hc *http.Client) Client {
	return oaiClient{openai.NewClient(option.WithBaseURL(base+"/v1"), option.WithAPIKey("x"), option.WithHTTPClient(hc), option.WithMaxRetries(0))}
}

func (oaiClient) Build(c *fixture.Conv) any {
	p := openai.ChatCompletionNewParams{
		Model:         c.Model,
		MaxTokens:     openai.Int(int64(c.MaxTokens)),
		StreamOptions: openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)},
		Messages:      []openai.ChatCompletionMessageParamUnion{openai.SystemMessage(c.System)},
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
	for _, t := range c.Tools {
		var s shared.FunctionParameters
		if err := json.Unmarshal(t.Schema, &s); err != nil {
			panic(err)
		}
		p.Tools = append(p.Tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{Name: t.Name, Description: openai.String(t.Description), Parameters: s}))
	}
	if len(p.Tools) > 0 {
		p.ToolChoice.OfAuto = openai.String("auto")
	}
	return p
}

// Send reads chunks by hand: reasoning_content is not modeled, so it comes
// from the delta's extra fields.
func (c oaiClient) Send(ctx context.Context, req any, first func()) (fixture.Result, error) {
	s := c.c.Chat.Completions.NewStreaming(ctx, req.(openai.ChatCompletionNewParams))
	defer s.Close()
	f := once{f: first}
	var text, reasoning strings.Builder
	var calls []fixture.Call
	var args []strings.Builder
	for s.Next() {
		for _, ch := range s.Current().Choices {
			d := ch.Delta
			if d.Content != "" {
				f.do()
				text.WriteString(d.Content)
			}
			if rf, ok := d.JSON.ExtraFields["reasoning_content"]; ok {
				var r string
				if err := json.Unmarshal([]byte(rf.Raw()), &r); err == nil && r != "" {
					f.do()
					reasoning.WriteString(r)
				}
			}
			for _, tc := range d.ToolCalls {
				for int(tc.Index) >= len(calls) {
					calls = append(calls, fixture.Call{})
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
		return fixture.Result{}, err
	}
	for i := range calls {
		calls[i].Args = args[i].String()
	}
	return fixture.Result{Text: text.String(), Reasoning: reasoning.String(), Calls: calls}, nil
}
