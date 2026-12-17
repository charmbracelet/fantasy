package libs

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"

	"charm.land/fantasy/v2/benchmarks/fixture"
)

type antClient struct{ c anthropic.Client }

func newAnthropic(base string, hc *http.Client) Client {
	return antClient{anthropic.NewClient(option.WithBaseURL(base), option.WithAPIKey("x"), option.WithHTTPClient(hc), option.WithMaxRetries(0))}
}

func (antClient) Build(c *fixture.Conv) any {
	p := anthropic.MessageNewParams{
		Model:     anthropic.Model(c.Model),
		MaxTokens: int64(c.MaxTokens),
		System:    []anthropic.TextBlockParam{{Text: c.System}},
	}
	for _, m := range c.Messages {
		switch m.Role {
		case "user":
			p.Messages = append(p.Messages, anthropic.NewUserMessage(anthropic.NewTextBlock(m.Text)))
		case "assistant":
			var blocks []anthropic.ContentBlockParamUnion
			if m.Text != "" {
				blocks = append(blocks, anthropic.NewTextBlock(m.Text))
			}
			for _, tc := range m.Calls {
				blocks = append(blocks, anthropic.NewToolUseBlock(tc.ID, json.RawMessage(tc.Args), tc.Name))
			}
			p.Messages = append(p.Messages, anthropic.NewAssistantMessage(blocks...))
		case "tool":
			p.Messages = append(p.Messages, anthropic.NewUserMessage(anthropic.ContentBlockParamUnion{OfToolResult: &anthropic.ToolResultBlockParam{
				ToolUseID: m.Result.CallID,
				Content:   []anthropic.ToolResultBlockParamContentUnion{{OfText: &anthropic.TextBlockParam{Text: m.Result.Text}}},
			}}))
		}
	}
	for _, t := range c.Tools {
		var s struct {
			Properties any      `json:"properties"`
			Required   []string `json:"required"`
		}
		if err := json.Unmarshal(t.Schema, &s); err != nil {
			panic(err)
		}
		p.Tools = append(p.Tools, anthropic.ToolUnionParam{OfTool: &anthropic.ToolParam{
			Name: t.Name, Description: anthropic.String(t.Description),
			InputSchema: anthropic.ToolInputSchemaParam{Properties: s.Properties, Required: s.Required},
		}})
	}
	if len(p.Tools) > 0 {
		p.ToolChoice.OfAuto = &anthropic.ToolChoiceAutoParam{}
	}
	return p
}

// Send reads events by hand; Message.Accumulate is the SDK's other way.
func (c antClient) Send(ctx context.Context, req any, first func()) (fixture.Result, error) {
	s := c.c.Messages.NewStreaming(ctx, req.(anthropic.MessageNewParams))
	defer s.Close()
	f := once{f: first}
	var text, reasoning strings.Builder
	var calls []fixture.Call
	var args []strings.Builder
	slot := map[int64]int{} // block index -> calls index
	for s.Next() {
		ev := s.Current()
		switch ev.Type {
		case "content_block_start":
			if ev.ContentBlock.Type == "tool_use" {
				slot[ev.Index] = len(calls)
				calls = append(calls, fixture.Call{ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name})
				args = append(args, strings.Builder{})
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				f.do()
				text.WriteString(ev.Delta.Text)
			case "thinking_delta":
				f.do()
				reasoning.WriteString(ev.Delta.Thinking)
			case "input_json_delta":
				args[slot[ev.Index]].WriteString(ev.Delta.PartialJSON)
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
