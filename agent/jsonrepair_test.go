package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/jsonrepair"
)

// TestJSONRepairHook wires jsonrepair.Tool into the agent and checks the
// two cases it exists for: malformed arguments and a double-encoded object.
func TestJSONRepairHook(t *testing.T) {
	type in struct {
		Path string `json:"path"`
	}
	for name, input := range map[string]string{
		"trailing comma": `{"path": "a.go",}`,
		"double encoded": `"{\"path\":\"a.go\"}"`,
		"single quotes":  `{'path': 'a.go'}`,
	} {
		t.Run(name, func(t *testing.T) {
			var got string
			read := agent.NewTool("read", "", func(_ context.Context, v in) (string, error) {
				got = v.Path
				return "ok", nil
			})
			call := fantasy.ToolCall{ID: "1", Name: "read", Input: jsontext.Value(input)}
			if !call.Input.IsValid() {
				call.Input, _ = jsontext.AppendQuote(nil, input)
				call.Invalid = true
			}
			a := &agent.Agent{Tools: []agent.Tool{read}, Repair: jsonrepair.Tool}
			b, err := a.RunTools(t.Context(), []fantasy.ToolCall{call}, func(agent.Event) bool { return true })
			if err != nil || got != "a.go" || len(b.Results) != 1 || b.Results[0].IsError {
				t.Fatalf("tool saw %q, results %+v", got, b.Results)
			}
		})
	}
}

func TestNewToolRequiresObjectInput(t *testing.T) {
	for name, build := range map[string]func(){
		"slice":  func() { agent.NewTool("t", "", func(context.Context, []string) (string, error) { return "", nil }) },
		"string": func() { agent.NewTool("t", "", func(context.Context, string) (string, error) { return "", nil }) },
		"int":    func() { agent.NewTool("t", "", func(context.Context, int) (string, error) { return "", nil }) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("NewTool accepted a non-object input type")
				}
			}()
			build()
		})
	}
	agent.NewTool("m", "", func(context.Context, map[string]any) (string, error) { return "", nil })
	agent.NewTool("p", "", func(context.Context, *struct{ A int }) (string, error) { return "", nil })
}
