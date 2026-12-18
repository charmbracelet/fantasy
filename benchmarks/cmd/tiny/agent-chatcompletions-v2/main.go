// Command agent-chatcompletions-v2 is a size program: fantasy v2's agent
// with three tools (view, ls, edit) and up to four steps over Chat
// Completions.
package main

import (
	"context"
	"os"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

func tool(name, schema string) agent.Tool {
	return agent.Tool{Name: name, Description: name + " a path", Schema: []byte(schema),
		Run: func(context.Context, fantasy.ToolCall) (agent.Result, error) { return agent.Text(name + " done"), nil }}
}

func main() {
	m := &chatcompletions.Client{Transport: transport.Client{BaseURL: os.Args[1] + "/v1", Auth: transport.Bearer("x")}}
	a := &agent.Agent{Model: m, Request: fantasy.Request{Model: "m", MaxTokens: 64}, Tools: []agent.Tool{
		tool("view", `{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}`),
		tool("ls", `{"type":"object","properties":{"path":{"type":"string"}}}`),
		tool("edit", `{"type":"object","properties":{"file_path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"}},"required":["file_path","old_string","new_string"]}`),
	}}
	s := &agent.State{Messages: []fantasy.Message{fantasy.User("read main.go")}}
	steps := 0
	for ev, err := range a.Run(context.Background(), s) {
		if err != nil {
			panic(err)
		}
		if _, ok := ev.(agent.StepDone); ok {
			if steps++; steps == 4 {
				break
			}
		}
	}
	if steps == 2 {
		os.Stdout.WriteString("ok\n")
	}
}
