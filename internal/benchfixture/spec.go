package benchfixture

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Wire APIs. Invoke is Anthropic Messages inside Bedrock eventstream
// chunk frames (InvokeModelWithResponseStream).
const (
	ChatCompletions = "chatcompletions"
	Messages        = "messages"
	Responses       = "responses"
	GenerateContent = "generatecontent"
	Converse        = "converse"
	Invoke          = "invoke"
)

// APIs lists every wire API with recorded templates.
var APIs = [...]string{ChatCompletions, Messages, Responses, GenerateContent, Converse, Invoke}

// Spec is a reply to stream: reasoning deltas, then text deltas, then
// tool calls whose arguments arrive in fragments.
type Spec struct {
	API       string
	Reasoning []string
	Text      []string
	Calls     []StreamCall
}

// StreamCall is one streamed tool call. Frags joined is a JSON object.
type StreamCall struct {
	ID, Name string
	Frags    []string
}

// Deltas counts the content deltas in s as they appear on the wire:
// generateContent sends each call's arguments whole.
func (s Spec) Deltas() int {
	n := len(s.Reasoning) + len(s.Text)
	for _, c := range s.Calls {
		if s.API == GenerateContent {
			n++
		} else {
			n += len(c.Frags)
		}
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

func poolAPI(api string) string {
	if api == Invoke {
		return Messages
	}
	return api
}

// cycle returns n strings from pool starting at off.
func cycle(pool []string, n, off int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = pool[(off+i)%len(pool)]
	}
	return out
}

// textDeltas mixes recorded prose with code: every fourth run of 40
// deltas is corpus text cut to the recorded delta lengths, as when an
// answer quotes code. Code carries the escapes (\n, \t, \") that prose
// mostly lacks.
func textDeltas(pool []string, n, off int) []string {
	out := cycle(pool, n, off)
	pos := off * 131
	for i := range out {
		if (i/40)%4 != 3 {
			continue
		}
		l := max(1, len(out[i]))
		out[i] = window(pos, l)
		pos += len(out[i])
	}
	return out
}

// quote returns s JSON-escaped, without the quotes, as providers send it
// (no HTML escaping).
func quote(s string) string {
	b, err := jsontext.AppendQuote(nil, s)
	if err != nil {
		panic(err)
	}
	return string(b[1 : len(b)-1])
}

// writeArgs is a write call's JSON arguments with content of n corpus bytes.
func writeArgs(path string, off, n int) string {
	return `{"file_path":"` + path + `","content":"` + quote(window(off, n)) + `"}`
}

// split cuts args into exactly n fragments whose lengths cycle through
// the recorded fragment lengths, at rune boundaries; the last takes the
// rest.
func split(args string, lens []int, n int) []string {
	out := make([]string, 0, n)
	pos := 0
	for i := 0; i < n-1 && pos < len(args); i++ {
		end := min(len(args), pos+lens[i%len(lens)])
		for end < len(args) && !utf8.RuneStart(args[end]) {
			end++
		}
		out = append(out, args[pos:end])
		pos = end
	}
	if pos < len(args) {
		out = append(out, args[pos:])
	}
	return out
}

// longArgs builds write arguments that split into exactly n fragments of
// the recorded lengths, with a short last one.
func longArgs(path string, off int, lens []int, n int) []string {
	total := 0
	for i := range n - 1 {
		total += lens[i%len(lens)]
	}
	// The escaped length grows with the raw length; find the largest raw
	// length that still leaves a last fragment.
	lo, hi := 1, total
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if len(writeArgs(path, off, mid)) <= total+8 {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	args := writeArgs(path, off, lo)
	for len(args) <= total { // pad so the last fragment is never empty
		lo++
		args = writeArgs(path, off, lo)
	}
	frags := split(args, lens, n)
	if len(frags) != n {
		panic(fmt.Sprintf("benchfixture: %d fragments, want %d", len(frags), n))
	}
	return frags
}

func lengths(pool []string) []int {
	out := make([]int, len(pool))
	for i, s := range pool {
		out[i] = max(1, len(s))
	}
	return out
}

func callID(api string, n int) string {
	switch api {
	case Messages, Invoke:
		return fmt.Sprintf("toolu_01%022d", n)
	case Converse:
		return fmt.Sprintf("tooluse_%022d", n)
	}
	return fmt.Sprintf("call_%024d", n)
}

// LongDeltas is the nominal size of Long: 2,000 reasoning, 2,000 text and
// two tool calls of 500 argument fragments.
const LongDeltas = 5000

// Long is the long stream for api: recorded reasoning and text deltas
// (text mixed with code), then two write calls whose arguments carry
// corpus source, cut at the recorded fragment lengths. generateContent
// sends each call whole, so its Deltas is 4,002.
func Long(api string) Spec {
	r := record(poolAPI(api))
	s := Spec{API: api, Reasoning: cycle(r.Pools["reasoning"], 2000, 0), Text: textDeltas(r.Pools["text"], 2000, 0)}
	for i, path := range []string{"/src/stream.go", "/src/stream_test.go"} {
		c := StreamCall{ID: callID(api, i+1), Name: "write"}
		if api == GenerateContent {
			c.Frags = []string{writeArgs(path, i*50_000, 8_000)}
		} else {
			c.Frags = longArgs(path, i*50_000, lengths(r.Pools["args"]), 500)
		}
		s.Calls = append(s.Calls, c)
	}
	return s
}

// Step is agent step n's reply: 20 recorded text deltas and a view call
// split at the recorded fragment lengths.
func Step(api string, n int) Spec {
	r := record(poolAPI(api))
	call := StepCall(n)
	s := Spec{API: api, Text: cycle(r.Pools["text"], 20, n*20)}
	frags := []string{call.Args}
	if api != GenerateContent {
		frags = split(call.Args, lengths(r.Pools["args"]), 1+len(call.Args)/4)
	}
	s.Calls = []StreamCall{{ID: callID(api, n), Name: call.Name, Frags: frags}}
	return s
}

// Final is a text-only reply that ends an agent loop.
func Final(api string) Spec {
	return Spec{API: api, Text: cycle(record(poolAPI(api)).Pools["text"], 20, 7)}
}

// Tiny is a one-delta reply, for time to first event.
func Tiny(api string) Spec { return Spec{API: api, Text: []string{"ok"}} }
