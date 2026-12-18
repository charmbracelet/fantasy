// Package v2 adapts fantasy v2 (this repository) for every wire API it
// speaks without third-party dependencies; package converse adds the
// SigV4-signed Converse client, which needs aws-sdk-go-v2.
package v2

import (
	"context"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/transport"
)

func lib(name, api string, m func(base string, hc *http.Client) fantasy.Model) libs.Lib {
	return libs.Lib{Name: "fantasy v2 " + name, API: api, Role: libs.RoleV2, New: func(base string, hc *http.Client) libs.Client {
		return Client{M: m(base, hc), Model: model(api)}
	}}
}

func model(api string) string {
	if api == bf.Invoke || api == bf.Converse {
		return "us.anthropic.claude-haiku-4-5-20251001-v1:0"
	}
	return "m"
}

// Chat is api/chatcompletions.
func Chat() libs.Lib {
	return lib("chatcompletions", bf.ChatCompletions, func(base string, hc *http.Client) fantasy.Model {
		return &chatcompletions.Client{Transport: transport.Client{BaseURL: base + "/v1", HTTP: hc, Auth: transport.Bearer("x")}}
	})
}

// Messages is api/messages.
func Messages() libs.Lib {
	return lib("messages", bf.Messages, func(base string, hc *http.Client) fantasy.Model {
		return &messages.Client{Transport: transport.Client{BaseURL: base, HTTP: hc, Auth: transport.Header("x-api-key", "x")}}
	})
}

// Responses is api/responses.
func Responses() libs.Lib {
	return lib("responses", bf.Responses, func(base string, hc *http.Client) fantasy.Model {
		return &responses.Client{Transport: transport.Client{BaseURL: base + "/v1", HTTP: hc, Auth: transport.Bearer("x")}}
	})
}

// GenerateContent is api/generatecontent.
func GenerateContent() libs.Lib {
	return lib("generatecontent", bf.GenerateContent, func(base string, hc *http.Client) fantasy.Model {
		return &generatecontent.Client{Transport: transport.Client{BaseURL: base + "/v1beta", HTTP: hc, Auth: transport.Header("x-goog-api-key", "x")}}
	})
}

// Invoke is adapters/bedrock.NewMessages: Messages over InvokeModel with a
// Bedrock API key, the wire fantasy v1's bedrock provider speaks.
func Invoke() libs.Lib {
	return lib("bedrock (invoke)", bf.Invoke, func(base string, hc *http.Client) fantasy.Model {
		return &messages.Client{Transport: transport.Client{BaseURL: base, HTTP: hc, Auth: transport.Bearer("x")}, Adapter: bedrock.MessagesAdapter()}
	})
}

// Client wraps any fantasy v2 model.
type Client struct {
	M     fantasy.Model
	Model string
}

func (Client) Tools(tools []bf.Tool) any { return bf.ToolSpecs(tools) }

func (c Client) Build(conv *bf.Conv, tools any) any {
	r := &fantasy.Request{Model: c.Model, MaxTokens: conv.MaxTokens, Messages: bf.History(conv.Messages), Tools: tools.([]fantasy.ToolSpec)}
	if conv.System != "" {
		r.System = []fantasy.Part{fantasy.TextPart(conv.System)}
	}
	return r
}

func (c Client) Send(ctx context.Context, req any, first func()) (bf.Result, error) {
	f := libs.Once{F: first}
	var acc fantasy.Accumulator
	for ev, err := range c.M.Stream(ctx, req.(*fantasy.Request)) {
		if err != nil {
			return bf.Result{}, err
		}
		if ev.Kind == fantasy.EventTextDelta || ev.Kind == fantasy.EventReasoningDelta {
			f.Do()
		}
		acc.Add(ev)
	}
	return result(acc.Response().Message.Parts), nil
}

func result(parts []fantasy.Part) bf.Result {
	var r bf.Result
	var text, reasoning strings.Builder
	for _, p := range parts {
		switch p.Kind {
		case fantasy.PartText:
			text.WriteString(p.Text)
		case fantasy.PartReasoning:
			reasoning.WriteString(p.Reasoning.Text)
		case fantasy.PartToolCall:
			r.Calls = append(r.Calls, bf.Call{ID: p.ToolCall.ID, Name: p.ToolCall.Name, Args: string(p.ToolCall.Input)})
		}
	}
	r.Text, r.Reasoning = text.String(), reasoning.String()
	return r
}

// Agent runs the v2 agent loop over chat completions: the 20 tools, of
// which the model only ever calls view.
func Agent() libs.AgentLib {
	return libs.AgentLib{Name: "fantasy v2 agent (chatcompletions)", API: bf.ChatCompletions, Role: libs.RoleV2,
		New: func(base string, hc *http.Client) libs.AgentRunner {
			return agentRunner{&chatcompletions.Client{Transport: transport.Client{BaseURL: base + "/v1", HTTP: hc, Auth: transport.Bearer("x")}}}
		}}
}

type agentRunner struct{ m fantasy.Model }

func (a agentRunner) Run(ctx context.Context, conv *bf.Conv, steps int, result func(int) string) error {
	var tools []agent.Tool
	n := 0
	for _, t := range conv.Tools {
		tools = append(tools, agent.Tool{Name: t.Name, Description: t.Description, Schema: []byte(t.Schema),
			Run: func(context.Context, fantasy.ToolCall) (agent.Result, error) {
				r := result(n)
				n++
				return agent.Text(r), nil
			}})
	}
	ag := &agent.Agent{Model: a.m, Tools: tools, Request: fantasy.Request{Model: "m", MaxTokens: conv.MaxTokens, System: []fantasy.Part{fantasy.TextPart(conv.System)}}}
	s := &agent.State{Messages: bf.History(conv.Messages)}
	done := 0
	for ev, err := range ag.Run(ctx, s) {
		if err != nil {
			return err
		}
		if _, ok := ev.(agent.StepDone); ok {
			if done++; done == steps {
				break
			}
		}
	}
	if n != steps {
		return libs.StepsError(n, steps)
	}
	return nil
}
