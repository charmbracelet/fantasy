package chatcompletions

import (
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

var (
	bedrockTags = Tags{Open: "<reasoning>", Close: "</reasoning>"}
	thinkTags   = Tags{Open: "<think>", Close: "</think>"}
	r1Tags      = Tags{Open: "<think>", Close: "</think>", StartInside: true}
)

// contentChunks renders one chunk per content delta, then a finish chunk.
func contentChunks(deltas ...string) string {
	var chunks []string
	for _, d := range deltas {
		q, _ := jsontext.AppendQuote(nil, d)
		chunks = append(chunks, `{"choices":[{"delta":{"content":`+string(q)+`}}]}`)
	}
	return sseBody(append(chunks, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`)...)
}

func collectTags(t *testing.T, body string, tags Tags) (*fantasy.Response, []item) {
	var tp *Tags
	if tags != (Tags{}) {
		tp = &tags
	}
	t.Helper()
	var items []item
	resp, err := fantasy.Collect(func(yield func(fantasy.Event, error) bool) {
		s := newStream("m", nil, func(ev fantasy.Event, err error) bool {
			items = append(items, item{ev, err})
			return yield(ev, err)
		}, false)
		s.tags = newTagSplitter(tp)
		s.run(sse.NewReader(strings.NewReader(body)), nil, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	checkContract(t, items)
	return resp, items
}

// seg is a part reduced to kind and text, for comparison.
type seg struct {
	reasoning bool
	text      string
}

func segs(r *fantasy.Response) []seg {
	var out []seg
	for _, p := range r.Message.Parts {
		switch p.Kind {
		case fantasy.PartText:
			out = append(out, seg{false, p.Text})
		case fantasy.PartReasoning:
			if p.Reasoning.Producer != fantasy.ProducerOf(API, "m") {
				panic("producer " + p.Reasoning.Producer)
			}
			out = append(out, seg{true, p.Reasoning.Text})
		case fantasy.PartToolCall:
			out = append(out, seg{false, "call:" + p.ToolCall.Name})
		}
	}
	return out
}

func (s seg) String() string {
	if s.reasoning {
		return fmt.Sprintf("R%q", s.text)
	}
	return fmt.Sprintf("T%q", s.text)
}

func equalSegs(a, b []seg) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestReasoningTags(t *testing.T) {
	tests := []struct {
		name   string
		tags   Tags
		deltas []string
		want   []seg
	}{
		{
			name:   "Bedrock gpt-oss: self-contained pairs merge into one part",
			tags:   bedrockTags,
			deltas: []string{`<reasoning>The user says ... Just "pine</reasoning>`, `<reasoning>apple".</reasoning>`, "pineapple"},
			want:   []seg{{true, `The user says ... Just "pineapple".`}, {false, "pineapple"}},
		},
		{
			name:   "think tags split across chunks",
			tags:   thinkTags,
			deltas: []string{"<th", "ink>Let me", " think</th", "ink>\n\nThe answer", " is 4."},
			want:   []seg{{true, "Let me think"}, {false, "The answer is 4."}},
		},
		{
			name:   "R1: implicit open, reasoning until the close tag",
			tags:   r1Tags,
			deltas: []string{"Okay, so", " 2+2.</think>", "\n\n", "4"},
			want:   []seg{{true, "Okay, so 2+2."}, {false, "4"}},
		},
		{
			name:   "R1: an explicit open tag at the start is consumed",
			tags:   r1Tags,
			deltas: []string{"<thi", "nk>\nhmm</think>ok"},
			want:   []seg{{true, "\nhmm"}, {false, "ok"}},
		},
		{
			name:   "text, reasoning, text",
			tags:   thinkTags,
			deltas: []string{"Hi <think>wait</think> there"},
			want:   []seg{{false, "Hi "}, {true, "wait"}, {false, " there"}},
		},
		{
			name:   "only the separator is dropped: indentation survives",
			tags:   thinkTags,
			deltas: []string{"<think>x</think>\n\n    indented();\n"},
			want:   []seg{{true, "x"}, {false, "    indented();\n"}},
		},
		{
			name:   "at most two line breaks are dropped",
			tags:   thinkTags,
			deltas: []string{"<think>x</think>\n", "\n\n\nfour"},
			want:   []seg{{true, "x"}, {false, "\n\nfour"}},
		},
		{
			name:   "CRLF separator, split across chunks",
			tags:   thinkTags,
			deltas: []string{"<think>x</think>\r", "\n\r", "\nok\r\n"},
			want:   []seg{{true, "x"}, {false, "ok\r\n"}},
		},
		{
			name:   "markdown hard break after the separator survives",
			tags:   thinkTags,
			deltas: []string{"<think>x</think>\nline one  \nline two"},
			want:   []seg{{true, "x"}, {false, "line one  \nline two"}},
		},
		{
			name:   "code fence right after the close tag",
			tags:   thinkTags,
			deltas: []string{"<think>x</think>```go\n\tfmt.Println()\n```"},
			want:   []seg{{true, "x"}, {false, "```go\n\tfmt.Println()\n```"}},
		},
		{
			name:   "separator then end of stream stays text",
			tags:   thinkTags,
			deltas: []string{"<think>x</think>\n\n"},
			want:   []seg{{true, "x"}, {false, "\n\n"}},
		},
		{
			name:   "CRLF separator split, then end of stream",
			tags:   thinkTags,
			deltas: []string{"<think>x</think>\r", "\n"},
			want:   []seg{{true, "x"}, {false, "\r\n"}},
		},
		{
			name:   "separator before another open tag is dropped, pairs merge",
			tags:   thinkTags,
			deltas: []string{"<think>a</think>\n", "\n<think>b</think>c"},
			want:   []seg{{true, "ab"}, {false, "c"}},
		},
		{
			name:   "unterminated reasoning closes at end of stream",
			tags:   thinkTags,
			deltas: []string{"<think>still going", " and </thi"},
			want:   []seg{{true, "still going and </thi"}},
		},
		{
			name:   "a partial open tag that never completes is text",
			tags:   thinkTags,
			deltas: []string{"a <", "b", " <thi"},
			want:   []seg{{false, "a <b <thi"}},
		},
		{
			name:   "stray close tag outside reasoning is text",
			tags:   thinkTags,
			deltas: []string{"x</think>y"},
			want:   []seg{{false, "x</think>y"}},
		},
		{
			name:   "off: tags are plain text",
			deltas: []string{"<think>x</think>y"},
			want:   []seg{{false, "<think>x</think>y"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, _ := collectTags(t, contentChunks(tt.deltas...), tt.tags)
			if got := segs(resp); !equalSegs(got, tt.want) {
				t.Errorf("got  %v\nwant %v", got, tt.want)
			}
		})
	}
}

// TestReasoningTagsEveryOffset splits the content at every byte offset
// (and every pair of offsets) and expects the same parts each time.
func TestReasoningTagsEveryOffset(t *testing.T) {
	for _, c := range []struct {
		tags    Tags
		content string
	}{
		{bedrockTags, `<reasoning>The user says ... Just "pine</reasoning><reasoning>apple".</reasoning>pineapple`},
		{thinkTags, "pre <think>a<b</think> \n mid <think>c</think>post<"},
		{r1Tags, "<think>x</think>\n\ny"},
		{r1Tags, "no open</think>tail"},
	} {
		whole, _ := collectTags(t, contentChunks(c.content), c.tags)
		want := segs(whole)
		for i := range len(c.content) + 1 {
			for j := i; j <= len(c.content); j++ {
				resp, _ := collectTags(t, contentChunks(c.content[:i], c.content[i:j], c.content[j:]), c.tags)
				if got := segs(resp); !equalSegs(got, want) {
					t.Fatalf("%v split at %d,%d:\n got  %v\nwant %v", c.content, i, j, got, want)
				}
			}
		}
	}
}

// toolChunk is a complete call in one delta.
func toolChunk(i int) string {
	return fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":%d,"id":"c%d","type":"function","function":{"name":"f%d","arguments":"{}"}}]}}]}`, i, i, i)
}

func contentChunk(d string) string {
	q, _ := jsontext.AppendQuote(nil, d)
	return `{"choices":[{"delta":{"content":` + string(q) + `}}]}`
}

// TestReasoningTagsWithToolCalls checks source order: content held back
// as a possible tag is settled before a tool call, so a tag cannot span one.
func TestReasoningTagsWithToolCalls(t *testing.T) {
	finish := `{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`
	tests := []struct {
		name   string
		chunks []string
		want   []seg
	}{
		{
			name:   "an unresolved prefix, a tool call, then the end",
			chunks: []string{contentChunk("pre<"), toolChunk(0), finish},
			want:   []seg{{false, "pre<"}, {false, "call:f0"}},
		},
		{
			// The rest never completes the open tag, so "</think>" is a stray
			// close outside reasoning and stays literal too.
			name:   "a prefix, a tool call, then the rest of the tag",
			chunks: []string{contentChunk("pre<thi"), toolChunk(0), contentChunk("nk>x</think>post"), finish},
			want:   []seg{{false, "pre<thi"}, {false, "call:f0"}, {false, "nk>x</think>post"}},
		},
		{
			name:   "a close tag split around a call stays literal reasoning",
			chunks: []string{contentChunk("<think>need the wea"), contentChunk("ther</th"), toolChunk(0), contentChunk("ink>after"), finish},
			want:   []seg{{true, "need the weather</th"}, {false, "call:f0"}, {true, "ink>after"}},
		},
		{
			name:   "the separator is not dropped across a call",
			chunks: []string{contentChunk("<think>plan</think>"), toolChunk(0), contentChunk("\n\nafter"), finish},
			want:   []seg{{true, "plan"}, {false, "call:f0"}, {false, "\n\nafter"}},
		},
		{
			name:   "separator split across chunks, then a tool call",
			chunks: []string{contentChunk("<think>plan</think>\n"), contentChunk("\n"), toolChunk(0), finish},
			want:   []seg{{true, "plan"}, {false, "\n\n"}, {false, "call:f0"}},
		},
		{
			name: "separator, then reasoning_content",
			chunks: []string{contentChunk("<think>a</think>\n\n"), `{"choices":[{"delta":{"reasoning_content":"more"}}]}`,
				contentChunk("ans"), `{"choices":[{"delta":{},"finish_reason":"stop"}]}`}, // no call, so not a tool_calls finish
			want: []seg{{true, "a"}, {false, "\n\n"}, {true, "more"}, {false, "ans"}},
		},
		{
			name:   "content and a call in one delta",
			chunks: []string{`{"choices":[{"delta":{"content":"<think>plan</think>Calling.","tool_calls":[{"index":0,"id":"c0","type":"function","function":{"name":"f0","arguments":"{}"}}]}}]}`, finish},
			want:   []seg{{true, "plan"}, {false, "Calling."}, {false, "call:f0"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, _ := collectTags(t, sseBody(tt.chunks...), thinkTags)
			if got := segs(resp); !equalSegs(got, tt.want) {
				t.Fatalf("got  %v\nwant %v", got, tt.want)
			}
		})
	}
}

// TestReasoningTagsClient covers the option end to end: a streamed reply,
// a non-streamed JSON reply, and replay as reasoning_content.
func TestReasoningTagsClient(t *testing.T) {
	json := `{"id":"r","object":"chat.completion","model":"openai.gpt-oss-120b","choices":[{"index":0,"message":{"role":"assistant","content":"<reasoning>Fruit.</reasoning>pineapple"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`
	for _, tt := range []struct {
		name, ctype, body string
	}{
		{"stream", "text/event-stream", contentChunks("<reasoning>Fru", "it.</reasoning>", "pineapple")},
		{"json", "application/json; charset=utf-8", json},
	} {
		rt := &fixedRT{status: 200, body: tt.body, header: http.Header{"Content-Type": {tt.ctype}}}
		c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: rt}}, Options: Options{ReasoningTags: &bedrockTags}}
		req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("fruit?")}}
		resp, err := fantasy.Generate(t.Context(), c, req)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if got := segs(resp); !equalSegs(got, []seg{{true, "Fruit."}, {false, "pineapple"}}) || resp.Finish != fantasy.FinishStop {
			t.Fatalf("%s: got %v %v", tt.name, got, resp.Finish)
		}
		// Replay sends reasoning_content, never the tags.
		w, err := NewRequest(&fantasy.Request{Model: "m", Messages: []fantasy.Message{req.Messages[0], resp.Message}}, &c.Options)
		if err != nil {
			t.Fatal(err)
		}
		if m := w.Messages[1]; m.ReasoningContent != "Fruit." || m.Content.Text != "pineapple" {
			t.Fatalf("%s: replay %+v", tt.name, m)
		}
	}
}

// refSegs is the reference: a one-pass split of whole pieces of content,
// where each piece is the content between tool calls (call i follows
// piece i). Tags never span a call, and a call cancels the separator.
func refSegs(pieces []string, tags Tags) []seg {
	var out []seg
	afterCall := false // a part never continues across a call
	add := func(r bool, s string) {
		if s == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].reasoning == r && !afterCall {
			out[n-1].text += s
			return
		}
		out = append(out, seg{r, s})
		afterCall = false
	}
	inside, breaks := tags.StartInside, 0
	for p, content := range pieces {
		if p == 0 && inside && tags.Open != "" {
			content = strings.TrimPrefix(content, tags.Open)
		}
		for {
			tag := tags.Close
			if !inside {
				tag = tags.Open
			}
			i := strings.Index(content, tag)
			if tag == "" || i < 0 {
				i = len(content)
			}
			s := content[:i]
			if !inside && breaks > 0 {
				// Drop up to two line breaks after a Close tag, but only when
				// something follows in this piece (text or a tag); otherwise
				// the separator is literal text.
				orig := s
				for ; breaks > 0; breaks-- {
					if strings.HasPrefix(s, "\n") {
						s = s[1:]
					} else if strings.HasPrefix(s, "\r\n") {
						s = s[2:]
					} else {
						break
					}
				}
				if s == "" && i == len(content) {
					s = orig
				}
				breaks = 0
			}
			add(inside, s)
			if i == len(content) {
				break
			}
			content = content[i+len(tag):]
			inside = !inside
			breaks = 0
			if !inside {
				breaks = 2
			}
		}
		if p < len(pieces)-1 {
			breaks = 0
			out = append(out, seg{false, fmt.Sprintf("call:f%d", p)})
			afterCall = true
		}
	}
	return out
}

// FuzzReasoningTags cuts content into chunks at fuzzed points, inserts tool
// calls at some of them, and checks the parts, in order, against refSegs.
func FuzzReasoningTags(f *testing.F) {
	f.Add(`<reasoning>a "pine</reasoning><reasoning>apple</reasoning> x`, uint64(0x0305070b), uint64(0), false)
	f.Add("<think>\nhm</think>\n\nok<thi", uint64(0x0102030405), uint64(0b101), true)
	f.Add("</think><think><<</</think", uint64(0xffff), uint64(0b10), false)
	f.Add("<think>x</think>\r\n\r\n  code", uint64(0x1111111111), uint64(0b1000), false)
	f.Add("<think>x</think>\n\n", uint64(0x11111), uint64(0), false)
	f.Add("<think>x</think>\r\n\rtail", uint64(0x1111111), uint64(0b10), false)
	f.Fuzz(func(t *testing.T, content string, cuts, calls uint64, startInside bool) {
		// The JSON body carries valid UTF-8 only; invalid bytes are a
		// decoder concern, tested elsewhere.
		if !utf8.ValidString(content) || len(content) >= 512 {
			return
		}
		tags := thinkTags
		if strings.Contains(content, "reasoning") {
			tags = bedrockTags
		}
		tags.StartInside = startInside
		var chunks []string
		pieces := []string{""}
		for rest := content; rest != ""; cuts, calls = cuts>>4, calls>>1 {
			n := min(len(rest), int(cuts&15)+1)
			// Each chunk is its own JSON string, so cut between runes.
			for n < len(rest) && !utf8.RuneStart(rest[n]) {
				n++
			}
			chunks = append(chunks, contentChunk(rest[:n]))
			pieces[len(pieces)-1] += rest[:n]
			rest = rest[n:]
			if calls&1 != 0 && rest != "" {
				chunks = append(chunks, toolChunk(len(pieces)-1))
				pieces = append(pieces, "")
			}
		}
		chunks = append(chunks, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		resp, _ := collectTags(t, sseBody(chunks...), tags)
		if got, want := segs(resp), refSegs(pieces, tags); !equalSegs(got, want) {
			t.Fatalf("%q in %q:\n got  %v\nwant %v", content, pieces, got, want)
		}
	})
}
