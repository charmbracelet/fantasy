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
		})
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
			want:   []seg{{false, "Hi "}, {true, "wait"}, {false, "there"}},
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

func TestReasoningTagsWithToolCalls(t *testing.T) {
	body := sseBody(
		`{"choices":[{"delta":{"content":"<think>need the wea"}}]}`,
		`{"choices":[{"delta":{"content":"ther</th","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"weather","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{"content":"ink>after"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
	resp, _ := collectTags(t, body, thinkTags)
	// The held-back "</th" waits across the call and completes the tag.
	want := []seg{{true, "need the weather"}, {false, "call:weather"}, {false, "after"}}
	if got := segs(resp); !equalSegs(got, want) || resp.Finish != fantasy.FinishToolCalls {
		t.Fatalf("got %v %v", got, resp.Finish)
	}
	body = sseBody(
		`{"choices":[{"delta":{"content":"<think>plan</think>Calling."}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"weather","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
	resp, _ = collectTags(t, body, thinkTags)
	want = []seg{{true, "plan"}, {false, "Calling."}, {false, "call:weather"}}
	if got := segs(resp); !equalSegs(got, want) {
		t.Fatalf("got %v", got)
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
		c := &Client{Client: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: rt}}, Options: Options{ReasoningTags: &bedrockTags}}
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

// refSegs is the reference: split the whole content in one pass.
func refSegs(content string, tags Tags) []seg {
	var out []seg
	add := func(r bool, s string) {
		if s == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].reasoning == r {
			out[n-1].text += s
			return
		}
		out = append(out, seg{r, s})
	}
	inside, trim := tags.StartInside, false
	if inside && tags.Open != "" {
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
		if !inside && trim {
			s = strings.TrimLeft(s, " \t\r\n")
			trim = s == ""
		}
		add(inside, s)
		if i == len(content) {
			return out
		}
		content = content[i+len(tag):]
		inside = !inside
		trim = trim || !inside
	}
}

// FuzzReasoningTags splits arbitrary content into chunks at fuzzed points
// and checks the parts match a one-pass split of the whole content.
func FuzzReasoningTags(f *testing.F) {
	f.Add(`<reasoning>a "pine</reasoning><reasoning>apple</reasoning> x`, uint64(0x0305070b), false)
	f.Add("<think>\nhm</think>\n\nok<thi", uint64(0x0102030405), true)
	f.Add("</think><think><<</</think", uint64(0xffff), false)
	f.Fuzz(func(t *testing.T, content string, cuts uint64, startInside bool) {
		// The JSON body carries valid UTF-8 only; invalid bytes are a
		// decoder concern, tested elsewhere.
		if utf8.ValidString(content) && len(content) < 512 {
			tags := thinkTags
			if strings.Contains(content, "reasoning") {
				tags = bedrockTags
			}
			tags.StartInside = startInside
			var deltas []string
			for rest := content; rest != ""; cuts >>= 4 {
				n := min(len(rest), int(cuts&15)+1)
				// Each chunk is its own JSON string, so cut between runes.
				for n < len(rest) && !utf8.RuneStart(rest[n]) {
					n++
				}
				deltas = append(deltas, rest[:n])
				rest = rest[n:]
			}
			resp, _ := collectTags(t, contentChunks(deltas...), tags)
			if got, want := segs(resp), refSegs(content, tags); !equalSegs(got, want) {
				t.Fatalf("%v in %q:\n got  %v\nwant %v", content, deltas, got, want)
			}
		}
	})
}
