// Package benchfixture is the input every benchmark in this repository
// shares, including the comparison harness in benchmarks/: a coding-agent
// conversation whose tool results are real Go source (testdata/corpus,
// copied from this repository), and long streams built by tiling events
// recorded in testdata/cassettes (recorded.json, see gen_test.go).
//
// Only tests and the benchmarks module import it, so it never reaches a
// program's binary.
package benchfixture

import (
	"embed"
	"encoding/json/jsontext"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"unicode/utf8"

	"charm.land/fantasy/v2"
)

//go:embed testdata/corpus/*.txt
var corpusFS embed.FS

var (
	corpusOnce sync.Once
	corpusText string
)

// Corpus is about 200 KB of this repository's Go source (sources and
// tests), the stand-in for what a coding agent reads. About 0.25% of its
// bytes are <, > or &, 4% are quotes, 3% newlines and 4% tabs.
func Corpus() string {
	corpusOnce.Do(func() {
		files, err := fs.Glob(corpusFS, "testdata/corpus/*.txt")
		if err != nil || len(files) == 0 {
			panic("benchfixture: no corpus")
		}
		var b strings.Builder
		for _, f := range files { // fs.Glob sorts
			data, err := corpusFS.ReadFile(f)
			if err != nil {
				panic(err)
			}
			b.Write(data)
		}
		corpusText = b.String()
	})
	return corpusText
}

// window returns n bytes of the corpus starting near off, cut at rune
// boundaries and wrapping around.
func window(off, n int) string {
	c := Corpus()
	var b strings.Builder
	off %= len(c)
	for b.Len() < n {
		for off > 0 && off < len(c) && !utf8.RuneStart(c[off]) {
			off++
		}
		end := min(len(c), off+n-b.Len())
		for end < len(c) && !utf8.RuneStart(c[end]) {
			end++
		}
		b.WriteString(c[off:end])
		off = end % len(c)
	}
	return b.String()
}

// Conv is an app-side conversation; each library converts it to its own
// types (Request does it for fantasy v2).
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

// Call is a tool call; Args is a JSON object.
type Call struct{ ID, Name, Args string }

// ToolResult answers the call CallID.
type ToolResult struct{ CallID, Name, Text string }

// Tool is a tool definition; Schema is a JSON Schema object.
type Tool struct {
	Name, Description string
	Schema            string
}

// Result is what a library hands back after draining a stream.
type Result struct {
	Text, Reasoning string
	Calls           []Call
}

// Turns is the number of tool turns in Big.
const Turns = 40

// FileBody is the i-th 40 KB tool result: a window of the corpus, so
// consecutive results differ.
func FileBody(i int) string { return window(i*7919, 40_000) }

// AddStep appends one assistant tool call and its result.
func (c *Conv) AddStep(text string, call Call, result string) {
	c.Messages = append(c.Messages,
		Msg{Role: "assistant", Text: text, Calls: []Call{call}},
		Msg{Role: "tool", Result: &ToolResult{CallID: call.ID, Name: call.Name, Text: result}})
}

// Base is a conversation with no history yet: a 20 KB system prompt,
// 20 tools and one user message.
func Base() *Conv {
	return &Conv{
		Model:     "m",
		System:    SystemPrompt(),
		Messages:  []Msg{{Role: "user", Text: "Read the files under api/ and explain how streaming works."}},
		Tools:     Tools(),
		MaxTokens: 4096,
	}
}

// StepCall is the view call of step i, as Big and the session use it.
func StepCall(i int) Call {
	return Call{ID: fmt.Sprintf("call_%d", i), Name: "view", Args: fmt.Sprintf(`{"file_path":"/src/f%d.go"}`, i)}
}

// Prefix is Base plus the first n tool turns of Big.
func Prefix(n int) *Conv {
	c := Base()
	for i := range n {
		c.AddStep("Let me read the next file.", StepCall(i), FileBody(i))
	}
	return c
}

// Big is the ~1.8 MB request: 40 tool turns with 40 KB results.
func Big() *Conv { return Prefix(Turns) }

// Small is the request used when the reply is what's measured.
func Small() *Conv {
	return &Conv{Model: "m", MaxTokens: 4096, Messages: []Msg{{Role: "user", Text: "hi"}}}
}

// Request converts c to a fantasy v2 request.
func Request(c *Conv) *fantasy.Request {
	r := &fantasy.Request{Model: c.Model, MaxTokens: c.MaxTokens}
	if c.System != "" {
		r.System = []fantasy.Part{fantasy.TextPart(c.System)}
	}
	r.Messages = History(c.Messages)
	r.Tools = ToolSpecs(c.Tools)
	return r
}

// History converts history to fantasy v2 messages.
func History(msgs []Msg) []fantasy.Message {
	out := make([]fantasy.Message, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case "user":
			out = append(out, fantasy.User(m.Text))
		case "assistant":
			msg := fantasy.Message{Role: fantasy.RoleAssistant}
			if m.Text != "" {
				msg.Parts = append(msg.Parts, fantasy.TextPart(m.Text))
			}
			for _, tc := range m.Calls {
				msg.Parts = append(msg.Parts, fantasy.ToolCallPart(fantasy.ToolCall{ID: tc.ID, Name: tc.Name, Input: jsontext.Value(tc.Args)}))
			}
			out = append(out, msg)
		case "tool":
			res := m.Result
			out = append(out, fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{
				fantasy.ToolResultPart(fantasy.ToolResult{CallID: res.CallID, Name: res.Name, Parts: []fantasy.Part{fantasy.TextPart(res.Text)}}),
			}})
		}
	}
	return out
}

// ToolSpecs converts tools to fantasy v2 specs.
func ToolSpecs(tools []Tool) []fantasy.ToolSpec {
	out := make([]fantasy.ToolSpec, 0, len(tools))
	for _, t := range tools {
		out = append(out, fantasy.ToolSpec{Name: t.Name, Description: t.Description, Schema: jsontext.Value(t.Schema)})
	}
	return out
}
