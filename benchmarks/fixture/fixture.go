// Package fixture holds the library-neutral inputs every library is fed:
// one coding-agent conversation and the recorded stream bodies.
package fixture

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Conv is an app-side conversation, converted to each library's types.
type Conv struct {
	Model     string
	System    string
	Messages  []Msg
	Tools     []Tool
	MaxTokens int
}

// Msg is one turn. Role is "user", "assistant" or "tool".
type Msg struct {
	Role   string
	Text   string
	Calls  []Call
	Result *ToolResult
}

type Call struct{ ID, Name, Args string }

type ToolResult struct{ CallID, Name, Text string }

type Tool struct {
	Name, Description string
	Schema            json.RawMessage
}

// Result is what a library hands back after draining a stream.
type Result struct {
	Text, Reasoning string
	Calls           []Call
}

const turns = 40

var schema = json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"file path"},"offset":{"type":"integer"}},"required":["path"]}`)

// FileBody is a ~40 KB tool result with characters JSON encoders treat
// differently (<, >, &, quotes, tabs).
func FileBody(i int) string {
	var b strings.Builder
	for b.Len() < 40_000 {
		fmt.Fprintf(&b, "%6d|\tif err := foo(\"%d\", x<y && y>z); err != nil {\n\t\treturn fmt.Errorf(\"bad: %%w\", err)\n\t}\n", b.Len(), i)
	}
	return b.String()
}

// Base is a conversation with no history yet.
func Base() *Conv {
	c := &Conv{
		Model:     "m",
		System:    strings.Repeat("You are Crush, a coding agent. Follow the rules <rules>& be concise.\n", 300),
		Messages:  []Msg{{Role: "user", Text: "read all the files"}},
		MaxTokens: 4096,
	}
	for i := range 20 {
		c.Tools = append(c.Tools, Tool{Name: fmt.Sprintf("tool%d", i), Description: strings.Repeat("Does a thing. ", 40), Schema: schema})
	}
	return c
}

// AddStep appends one assistant tool call and its result.
func (c *Conv) AddStep(text string, call Call, result string) {
	c.Messages = append(c.Messages,
		Msg{Role: "assistant", Text: text, Calls: []Call{call}},
		Msg{Role: "tool", Result: &ToolResult{CallID: call.ID, Name: call.Name, Text: result}})
}

// Big is the ~1.8 MB request: 40 tool turns with 40 KB results, 20 tools.
func Big() *Conv {
	c := Base()
	for i := range turns {
		c.AddStep("Let me read the next file.", Call{ID: fmt.Sprintf("call_%d", i), Name: "view", Args: fmt.Sprintf(`{"path":"/src/f%d.go"}`, i)}, FileBody(i))
	}
	return c
}
