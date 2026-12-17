package libs

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openaicompat"

	"charm.land/fantasy/v2/benchmarks/fixture"
)

type v1 struct{ m fantasy.LanguageModel }

func newV1OAI(base string, hc *http.Client) Client {
	p, err := openaicompat.New(openaicompat.WithBaseURL(base+"/v1"), openaicompat.WithAPIKey("x"), openaicompat.WithHTTPClient(hc))
	return newV1(p, err)
}

func newV1Ant(base string, hc *http.Client) Client {
	p, err := anthropic.New(anthropic.WithBaseURL(base), anthropic.WithAPIKey("x"), anthropic.WithHTTPClient(hc))
	return newV1(p, err)
}

func newV1(p fantasy.Provider, err error) Client {
	if err != nil {
		panic(err)
	}
	m, err := p.LanguageModel(context.Background(), "m")
	if err != nil {
		panic(err)
	}
	return v1{m}
}

func (v1) Build(c *fixture.Conv) any {
	p := fantasy.Prompt{fantasy.NewSystemMessage(c.System)}
	for _, m := range c.Messages {
		switch m.Role {
		case "user":
			p = append(p, fantasy.NewUserMessage(m.Text))
		case "assistant":
			msg := fantasy.Message{Role: fantasy.MessageRoleAssistant}
			if m.Text != "" {
				msg.Content = append(msg.Content, fantasy.TextPart{Text: m.Text})
			}
			for _, tc := range m.Calls {
				msg.Content = append(msg.Content, fantasy.ToolCallPart{ToolCallID: tc.ID, ToolName: tc.Name, Input: tc.Args})
			}
			p = append(p, msg)
		case "tool":
			p = append(p, fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
				fantasy.ToolResultPart{ToolCallID: m.Result.CallID, Output: fantasy.ToolResultOutputContentText{Text: m.Result.Text}},
			}})
		}
	}
	call := fantasy.Call{Prompt: p, MaxOutputTokens: new(int64(c.MaxTokens))}
	for _, t := range c.Tools {
		var s map[string]any
		if err := json.Unmarshal(t.Schema, &s); err != nil {
			panic(err)
		}
		// v1 anthropic silently drops "required" unless it is a []string.
		if r, ok := s["required"].([]any); ok {
			req := make([]string, len(r))
			for i, v := range r {
				req[i], _ = v.(string)
			}
			s["required"] = req
		}
		call.Tools = append(call.Tools, fantasy.FunctionTool{Name: t.Name, Description: t.Description, InputSchema: s})
	}
	if len(call.Tools) > 0 {
		call.ToolChoice = new(fantasy.ToolChoiceAuto) // what the v1 agent sends
	}
	return call
}

func (c v1) Send(ctx context.Context, req any, first func()) (fixture.Result, error) {
	s, err := c.m.Stream(ctx, req.(fantasy.Call))
	if err != nil {
		return fixture.Result{}, err
	}
	f := once{f: first}
	var text, reasoning strings.Builder
	var r fixture.Result
	for p := range s {
		switch p.Type {
		case fantasy.StreamPartTypeError:
			return fixture.Result{}, p.Error
		case fantasy.StreamPartTypeTextDelta:
			f.do()
			text.WriteString(p.Delta)
		case fantasy.StreamPartTypeReasoningDelta:
			f.do()
			reasoning.WriteString(p.Delta)
		case fantasy.StreamPartTypeToolCall:
			r.Calls = append(r.Calls, fixture.Call{ID: p.ID, Name: p.ToolCallName, Args: p.ToolCallInput})
		}
	}
	r.Text, r.Reasoning = text.String(), reasoning.String()
	return r, nil
}
