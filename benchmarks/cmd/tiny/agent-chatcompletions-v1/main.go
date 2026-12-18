// Command agent-chatcompletions-v1 is a size program: fantasy v1's agent
// with three tools (view, ls, edit) and up to four steps over Chat
// Completions (openaicompat).
package main

import (
	"context"
	"os"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openaicompat"
)

type input struct {
	FilePath  string `json:"file_path,omitempty" description:"file to read or edit"`
	Path      string `json:"path,omitempty" description:"directory to list"`
	OldString string `json:"old_string,omitempty" description:"text to replace"`
	NewString string `json:"new_string,omitempty" description:"replacement"`
}

func tool(name string) fantasy.AgentTool {
	return fantasy.NewAgentTool(name, name+" a path", func(context.Context, input, fantasy.ToolCall) (fantasy.ToolResponse, error) {
		return fantasy.NewTextResponse(name + " done"), nil
	})
}

func main() {
	p, err := openaicompat.New(openaicompat.WithBaseURL(os.Args[1]+"/v1"), openaicompat.WithAPIKey("x"))
	if err != nil {
		panic(err)
	}
	m, err := p.LanguageModel(context.Background(), "m")
	if err != nil {
		panic(err)
	}
	a := fantasy.NewAgent(m, fantasy.WithTools(tool("view"), tool("ls"), tool("edit")),
		fantasy.WithMaxOutputTokens(64), fantasy.WithStopConditions(fantasy.StepCountIs(4)))
	r, err := a.Stream(context.Background(), fantasy.AgentStreamCall{Prompt: "read main.go"})
	if err != nil {
		panic(err)
	}
	if len(r.Steps) == 2 {
		os.Stdout.WriteString("ok\n")
	}
}
