// Package genai adapts google.golang.org/genai on the Gemini API.
package genai

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"google.golang.org/genai"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Lib is google.golang.org/genai.
func Lib() libs.Lib {
	return libs.Lib{Name: "google genai", API: bf.GenerateContent, Role: libs.RoleSDK, New: func(base string, hc *http.Client) libs.Client {
		c, err := genai.NewClient(context.Background(), &genai.ClientConfig{APIKey: "x", Backend: genai.BackendGeminiAPI, HTTPClient: hc,
			HTTPOptions: genai.HTTPOptions{BaseURL: base + "/"}})
		if err != nil {
			panic(err)
		}
		return client{c}
	}}
}

type client struct{ c *genai.Client }

type request struct {
	model    string
	contents []*genai.Content
	config   *genai.GenerateContentConfig
}

func (client) Tools(tools []bf.Tool) any {
	decls := make([]*genai.FunctionDeclaration, 0, len(tools))
	for _, t := range tools {
		var s map[string]any
		if err := json.Unmarshal([]byte(t.Schema), &s); err != nil {
			panic(err)
		}
		decls = append(decls, &genai.FunctionDeclaration{Name: t.Name, Description: t.Description, ParametersJsonSchema: s})
	}
	if len(decls) == 0 {
		return []*genai.Tool(nil)
	}
	return []*genai.Tool{{FunctionDeclarations: decls}}
}

func (client) Build(c *bf.Conv, tools any) any {
	r := request{model: c.Model, config: &genai.GenerateContentConfig{MaxOutputTokens: int32(c.MaxTokens), Tools: tools.([]*genai.Tool)}}
	if c.System != "" {
		r.config.SystemInstruction = &genai.Content{Parts: []*genai.Part{{Text: c.System}}}
	}
	for _, m := range c.Messages {
		switch m.Role {
		case "user":
			r.contents = append(r.contents, &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: m.Text}}})
		case "assistant":
			msg := &genai.Content{Role: genai.RoleModel}
			if m.Text != "" {
				msg.Parts = append(msg.Parts, &genai.Part{Text: m.Text})
			}
			for _, tc := range m.Calls {
				var args map[string]any
				if err := json.Unmarshal([]byte(tc.Args), &args); err != nil {
					panic(err)
				}
				msg.Parts = append(msg.Parts, &genai.Part{FunctionCall: &genai.FunctionCall{ID: tc.ID, Name: tc.Name, Args: args}})
			}
			r.contents = append(r.contents, msg)
		case "tool":
			r.contents = append(r.contents, &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
				ID: m.Result.CallID, Name: m.Result.Name, Response: map[string]any{"output": m.Result.Text},
			}}}})
		}
	}
	return r
}

func (c client) Send(ctx context.Context, req any, first func()) (bf.Result, error) {
	r := req.(request)
	f := libs.Once{F: first}
	var text, reasoning strings.Builder
	var out bf.Result
	for resp, err := range c.c.Models.GenerateContentStream(ctx, r.model, r.contents, r.config) {
		if err != nil {
			return bf.Result{}, err
		}
		if len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
			continue
		}
		for _, p := range resp.Candidates[0].Content.Parts {
			switch {
			case p.FunctionCall != nil:
				args, err := json.Marshal(p.FunctionCall.Args)
				if err != nil {
					return bf.Result{}, err
				}
				out.Calls = append(out.Calls, bf.Call{ID: p.FunctionCall.ID, Name: p.FunctionCall.Name, Args: string(args)})
			case p.Thought:
				f.Do()
				reasoning.WriteString(p.Text)
			case p.Text != "":
				f.Do()
				text.WriteString(p.Text)
			}
		}
	}
	out.Text, out.Reasoning = text.String(), reasoning.String()
	return out, nil
}
