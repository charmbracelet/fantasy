// Package v1 adapts fantasy v1 (charm.land/fantasy). The providers live in
// subpackages so a binary links only the one it measures.
package v1

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"charm.land/fantasy"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Lib wraps provider p (built by mk) as a library for api.
func Lib(name, api, model string, mk func(base string, hc *http.Client) (fantasy.Provider, error)) libs.Lib {
	return libs.Lib{Name: "fantasy v1 " + name, API: api, Role: libs.RoleV1, New: func(base string, hc *http.Client) libs.Client {
		return New(mk(base, hc))(model)
	}}
}

// New returns a constructor for models of p.
func New(p fantasy.Provider, err error) func(model string) libs.Client {
	return func(model string) libs.Client {
		if err != nil {
			panic(err)
		}
		m, err := p.LanguageModel(context.Background(), model)
		if err != nil {
			panic(err)
		}
		return Client{m}
	}
}

// Client wraps a v1 language model.
type Client struct{ M fantasy.LanguageModel }

// Tools converts schemas to the map[string]any v1 wants.
func (Client) Tools(tools []bf.Tool) any { return Tools(tools) }

// Tools converts tool definitions for v1.
func Tools(tools []bf.Tool) []fantasy.Tool {
	out := make([]fantasy.Tool, 0, len(tools))
	for _, t := range tools {
		s := Schema(t.Schema)
		out = append(out, fantasy.FunctionTool{Name: t.Name, Description: t.Description, InputSchema: s})
	}
	return out
}

// Schema decodes a JSON Schema the way v1 needs it: v1 anthropic drops
// "required" unless it is a []string.
func Schema(raw string) map[string]any {
	var s map[string]any
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		panic(err)
	}
	if r, ok := s["required"].([]any); ok {
		req := make([]string, len(r))
		for i, v := range r {
			req[i], _ = v.(string)
		}
		s["required"] = req
	}
	return s
}

// Prompt converts the conversation to a v1 prompt.
func Prompt(c *bf.Conv) fantasy.Prompt {
	p := make(fantasy.Prompt, 0, len(c.Messages)+1)
	if c.System != "" {
		p = append(p, fantasy.NewSystemMessage(c.System))
	}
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
	return p
}

func (Client) Build(c *bf.Conv, tools any) any {
	call := fantasy.Call{Prompt: Prompt(c), MaxOutputTokens: new(int64(c.MaxTokens)), Tools: tools.([]fantasy.Tool)}
	if len(call.Tools) > 0 {
		call.ToolChoice = new(fantasy.ToolChoiceAuto) // what the v1 agent sends
	}
	return call
}

func (c Client) Send(ctx context.Context, req any, first func()) (bf.Result, error) {
	s, err := c.M.Stream(ctx, req.(fantasy.Call))
	if err != nil {
		return bf.Result{}, err
	}
	f := libs.Once{F: first}
	var text, reasoning strings.Builder
	var r bf.Result
	for p := range s {
		switch p.Type {
		case fantasy.StreamPartTypeError:
			return bf.Result{}, p.Error
		case fantasy.StreamPartTypeTextDelta:
			f.Do()
			text.WriteString(p.Delta)
		case fantasy.StreamPartTypeReasoningDelta:
			f.Do()
			reasoning.WriteString(p.Delta)
		case fantasy.StreamPartTypeToolCall:
			r.Calls = append(r.Calls, bf.Call{ID: p.ID, Name: p.ToolCallName, Args: p.ToolCallInput})
		}
	}
	r.Text, r.Reasoning = text.String(), reasoning.String()
	return r, nil
}

// Agent runs v1's agent loop on model m.
func Agent(name, api string, mk func(base string, hc *http.Client) (fantasy.Provider, error)) libs.AgentLib {
	return libs.AgentLib{Name: "fantasy v1 agent (" + name + ")", API: api, Role: libs.RoleV1, New: func(base string, hc *http.Client) libs.AgentRunner {
		m := New(mk(base, hc))("m").(Client).M
		return agentRunner{m}
	}}
}

type agentRunner struct{ m fantasy.LanguageModel }

type tool struct {
	info fantasy.ToolInfo
	run  func() string
	opts fantasy.ProviderOptions
}

func (t *tool) Info() fantasy.ToolInfo                       { return t.info }
func (t *tool) ProviderOptions() fantasy.ProviderOptions     { return t.opts }
func (t *tool) SetProviderOptions(o fantasy.ProviderOptions) { t.opts = o }
func (t *tool) Run(context.Context, fantasy.ToolCall) (fantasy.ToolResponse, error) {
	return fantasy.NewTextResponse(t.run()), nil
}

func (a agentRunner) Run(ctx context.Context, conv *bf.Conv, steps int, result func(int) string) error {
	n := 0
	var tools []fantasy.AgentTool
	for _, t := range conv.Tools {
		s := Schema(t.Schema)
		props, _ := s["properties"].(map[string]any)
		req, _ := s["required"].([]string)
		tools = append(tools, &tool{info: fantasy.ToolInfo{Name: t.Name, Description: t.Description, Parameters: props, Required: req},
			run: func() string { r := result(n); n++; return r }})
	}
	ag := fantasy.NewAgent(a.m, fantasy.WithSystemPrompt(conv.System), fantasy.WithTools(tools...),
		fantasy.WithMaxOutputTokens(int64(conv.MaxTokens)), fantasy.WithStopConditions(fantasy.StepCountIs(steps)))
	var prompt string
	var history []fantasy.Message
	for i, m := range Prompt(&bf.Conv{Messages: conv.Messages}) {
		if i == len(conv.Messages)-1 && m.Role == fantasy.MessageRoleUser {
			prompt = conv.Messages[i].Text
			break
		}
		history = append(history, m)
	}
	if _, err := ag.Stream(ctx, fantasy.AgentStreamCall{Prompt: prompt, Messages: history}); err != nil {
		return err
	}
	if n != steps {
		return libs.StepsError(n, steps)
	}
	return nil
}
