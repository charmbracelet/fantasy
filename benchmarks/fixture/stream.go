package fixture

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Spec is a response to stream: reasoning deltas, then text deltas, then
// tool calls whose arguments arrive in fragments.
type Spec struct {
	Reasoning []string
	Text      []string
	Calls     []StreamCall
}

type StreamCall struct {
	ID, Name string
	Frags    []string
}

// Deltas counts the content deltas in s.
func (s Spec) Deltas() int {
	n := len(s.Reasoning) + len(s.Text)
	for _, c := range s.Calls {
		n += len(c.Frags)
	}
	return n
}

// Want is the result every library should assemble from s.
func (s Spec) Want() Result {
	r := Result{Reasoning: strings.Join(s.Reasoning, ""), Text: strings.Join(s.Text, "")}
	for _, c := range s.Calls {
		r.Calls = append(r.Calls, Call{ID: c.ID, Name: c.Name, Args: strings.Join(c.Frags, "")})
	}
	return r
}

func words(prefix string, n int) []string {
	w := make([]string, n)
	for i := range w {
		w[i] = fmt.Sprintf(" %s%d", prefix, i)
	}
	return w
}

func argFrags(path string, n int) []string {
	f := []string{`{"path":"` + path + `","content":"`}
	for i := range n - 2 {
		f = append(f, fmt.Sprintf(" w%d", i))
	}
	return append(f, `"}`)
}

// Long is the 5,000-delta stream: 2,000 reasoning, 2,000 text and two
// tool calls of 500 argument fragments each.
func Long() Spec {
	return Spec{
		Reasoning: words("think", 2000),
		Text:      words("token", 2000),
		Calls: []StreamCall{
			{ID: "call_a", Name: "write", Frags: argFrags("/src/a.go", 500)},
			{ID: "call_b", Name: "write", Frags: argFrags("/src/b.go", 500)},
		},
	}
}

// Tiny is a one-delta reply, used for time to first event.
func Tiny() Spec { return Spec{Text: []string{"ok"}} }

// Step is one agent step's reply: some text and one view call.
func Step(n int) Spec {
	return Spec{
		Text:  words("step", 20),
		Calls: []StreamCall{{ID: fmt.Sprintf("call_%d", n), Name: "view", Frags: []string{`{"path":`, fmt.Sprintf(`"/src/f%d.go"}`, n)}}},
	}
}

func q(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// OpenAI renders s as a chat-completions SSE body.
func (s Spec) OpenAI() string {
	var b strings.Builder
	chunk := func(delta, finish string) {
		fmt.Fprintf(&b, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":%s,"finish_reason":%s}]}`+"\n\n", delta, finish)
	}
	chunk(`{"role":"assistant","content":""}`, "null")
	for _, d := range s.Reasoning {
		chunk(`{"reasoning_content":`+q(d)+`}`, "null")
	}
	for _, d := range s.Text {
		chunk(`{"content":`+q(d)+`}`, "null")
	}
	for i, c := range s.Calls {
		chunk(fmt.Sprintf(`{"tool_calls":[{"index":%d,"id":%s,"type":"function","function":{"name":%s,"arguments":""}}]}`, i, q(c.ID), q(c.Name)), "null")
		for _, f := range c.Frags {
			chunk(fmt.Sprintf(`{"tool_calls":[{"index":%d,"function":{"arguments":%s}}]}`, i, q(f)), "null")
		}
	}
	finish := `"stop"`
	if len(s.Calls) > 0 {
		finish = `"tool_calls"`
	}
	chunk(`{}`, finish)
	b.WriteString(`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5000,"total_tokens":5010}}` + "\n\ndata: [DONE]\n\n")
	return b.String()
}

// Anthropic renders s as a Messages SSE body.
func (s Spec) Anthropic() string {
	var b strings.Builder
	ev := func(name, data string) { fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", name, data) }
	ev("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`)
	idx := 0
	block := func(start string, deltas []string, delta func(string) string, extra ...string) {
		ev("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":%s}`, idx, start))
		for _, d := range deltas {
			ev("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, idx, delta(d)))
		}
		for _, e := range extra {
			ev("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, idx, e))
		}
		ev("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, idx))
		idx++
	}
	if len(s.Reasoning) > 0 {
		block(`{"type":"thinking","thinking":"","signature":""}`, s.Reasoning,
			func(d string) string { return `{"type":"thinking_delta","thinking":` + q(d) + `}` },
			`{"type":"signature_delta","signature":"c2lnbmF0dXJl"}`)
	}
	if len(s.Text) > 0 {
		block(`{"type":"text","text":""}`, s.Text, func(d string) string { return `{"type":"text_delta","text":` + q(d) + `}` })
	}
	for _, c := range s.Calls {
		block(fmt.Sprintf(`{"type":"tool_use","id":%s,"name":%s,"input":{}}`, q(c.ID), q(c.Name)), c.Frags,
			func(d string) string { return `{"type":"input_json_delta","partial_json":` + q(d) + `}` })
	}
	stop := `"end_turn"`
	if len(s.Calls) > 0 {
		stop = `"tool_use"`
	}
	ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":`+stop+`,"stop_sequence":null},"usage":{"output_tokens":5000}}`)
	ev("message_stop", `{"type":"message_stop"}`)
	return b.String()
}

// Body renders s for api ("openai" or "anthropic").
func (s Spec) Body(api string) string {
	if api == Anthropic {
		return s.Anthropic()
	}
	return s.OpenAI()
}

// Wire API families.
const (
	OpenAI    = "openai"
	Anthropic = "anthropic"
)
