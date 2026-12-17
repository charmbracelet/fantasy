package libs

import (
	"context"
	"encoding/json/jsontext"
	"net/http"

	fantasy "charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/benchmarks/fixture"
	"charm.land/fantasy/v2/transport"
)

type v2 struct{ m fantasy.Model }

func newV2CC(base string, hc *http.Client) Client {
	return v2{&chatcompletions.Client{Client: transport.Client{BaseURL: base + "/v1", HTTP: hc, Auth: transport.Bearer("x")}}}
}

func newV2Msg(base string, hc *http.Client) Client {
	return v2{&messages.Client{Client: transport.Client{BaseURL: base, HTTP: hc, Auth: transport.Header("x-api-key", "x")}}}
}

func (v2) Build(c *fixture.Conv) any {
	r := &fantasy.Request{Model: c.Model, MaxTokens: c.MaxTokens, System: []fantasy.Part{fantasy.TextPart(c.System)}}
	for _, m := range c.Messages {
		switch m.Role {
		case "user":
			r.Messages = append(r.Messages, fantasy.User(m.Text))
		case "assistant":
			msg := fantasy.Message{Role: fantasy.RoleAssistant}
			if m.Text != "" {
				msg.Parts = append(msg.Parts, fantasy.TextPart(m.Text))
			}
			for _, tc := range m.Calls {
				msg.Parts = append(msg.Parts, fantasy.ToolCallPart(fantasy.ToolCall{ID: tc.ID, Name: tc.Name, Input: jsontext.Value(tc.Args)}))
			}
			r.Messages = append(r.Messages, msg)
		case "tool":
			res := m.Result
			r.Messages = append(r.Messages, fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{
				fantasy.ToolResultPart(fantasy.ToolResult{CallID: res.CallID, Name: res.Name, Parts: []fantasy.Part{fantasy.TextPart(res.Text)}}),
			}})
		}
	}
	for _, t := range c.Tools {
		r.Tools = append(r.Tools, fantasy.ToolSpec{Name: t.Name, Description: t.Description, Schema: jsontext.Value(t.Schema)})
	}
	return r
}

func (c v2) Send(ctx context.Context, req any, first func()) (fixture.Result, error) {
	f := once{f: first}
	var acc fantasy.Accumulator
	for ev, err := range c.m.Stream(ctx, req.(*fantasy.Request)) {
		if err != nil {
			return fixture.Result{}, err
		}
		if ev.Kind == fantasy.EventTextDelta || ev.Kind == fantasy.EventReasoningDelta {
			f.do()
		}
		acc.Add(ev)
	}
	var r fixture.Result
	for _, p := range acc.Response().Message.Parts {
		switch p.Kind {
		case fantasy.PartText:
			r.Text += p.Text
		case fantasy.PartReasoning:
			r.Reasoning += p.Reasoning.Text
		case fantasy.PartToolCall:
			r.Calls = append(r.Calls, fixture.Call{ID: p.ToolCall.ID, Name: p.ToolCall.Name, Args: string(p.ToolCall.Input)})
		}
	}
	return r, nil
}
