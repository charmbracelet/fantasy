package benchfixture

import (
	"bytes"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "regenerate recorded.json from testdata/cassettes")

const cassettes = "../../testdata/cassettes"

// kindSpec picks recorded events for one template kind: the first max
// events, across files in order, whose name equals event (when set) and
// whose data contains every match and no not.
type kindSpec struct {
	kind   string
	files  []string // globs under testdata/cassettes, in priority order
	event  string
	match  []string
	not    []string
	max    int
	str    map[string]string // key -> placeholder for its string value
	num    map[string]string // key -> placeholder for its number value
	obj    map[string]string // key -> placeholder for its object value
	after  string            // substitute only after the first occurrence of this
	strict bool              // fail when no recording has the kind
}

// poolSpec collects every recorded delta string of a kind.
type poolSpec struct {
	pool  string
	files []string
	event string
	match []string
	not   []string
	key   string
	after string
}

type apiSpec struct {
	kinds []kindSpec
	pools []poolSpec
	// frames reads an eventstream body instead of SSE.
	frames bool
	// norm pins values that stay constant within one real stream (ids,
	// model names) but differ between the recordings templates come from;
	// it applies before the first normBefore, when set.
	norm       map[string]string
	normBefore string
}

var (
	chatFiles     = []string{"TestOpenAICommon/openai-gpt-5/*streaming*", "TestOpenAICommon/openai-gpt-4o/*streaming*"}
	chatReasoning = []string{"v2/hyper-prism-flash/*", "v2/bedrock-chat-qwen3-32b/*", "v2/omlx-qwen4-35b/*"}
	chatPoolFiles = []string{"TestOpenAICommon/*/*streaming*", "TestOpenAICompatibleCommon/*/*streaming*", "TestOpenRouterCommon/*/*streaming*",
		"v2/hyper-*/*", "v2/omlx-*/*", "v2/ollama-*/*", "v2/bedrock-chat*/*", "v2/bedrock-chat/*/*"}
	msgFiles      = []string{"v2/anthropic/*", "v2/messages/*"}
	msgPoolFiles  = []string{"v2/anthropic/*", "v2/messages/*", "v2/vertex-anthropic/*", "TestAnthropicCommon/*/*streaming*", "TestAnthropicThinking/*/*"}
	respFiles     = []string{"TestOpenAIResponsesWithSummaryThinking/openai-gpt-5/*streaming*", "TestOpenAIResponsesCommon/*/*streaming*", "v2/codex/*", "v2/codex-gpt-6-luna/*"}
	respPoolFiles = []string{"TestOpenAIResponses*/*/*streaming*", "v2/codex*/*", "v2/bedrock-responses*/*"}
	gcFiles       = []string{"v2/gemini/*", "v2/vertex-gemini/*", "TestGoogleThinking/*/*streaming*"}
	gcPoolFiles   = []string{"v2/gemini/*", "v2/vertex-gemini/*", "TestGoogleCommon/*/*streaming*", "TestGoogleThinking/*/*"}
	cvFiles       = []string{"v2/converse-claude-haiku-4-5/*"}
	cvPoolFiles   = []string{"v2/converse-*/*"}
)

func respKind(kind, event string, match []string, str map[string]string) kindSpec {
	return kindSpec{kind: kind, files: respFiles, event: event, match: match, max: 1, str: str,
		num: map[string]string{"output_index": phIndex, "sequence_number": phSeq}, strict: true}
}

var specs = map[string]apiSpec{
	"chatcompletions": {
		norm:       map[string]string{"id": "chatcmpl-DuLe5uYcQLe3hznEQpmI0pr8qyHJ8", "model": "gpt-5-2025-08-07", "created": "1782321945"},
		normBefore: `"choices"`,
		kinds: []kindSpec{
			{kind: "head", files: chatFiles, match: []string{`"role":"assistant"`}, max: 1, strict: true},
			{kind: "text", files: chatFiles, match: []string{`"delta":{"content":"`}, max: 8, str: map[string]string{"content": phDelta}, strict: true},
			{kind: "reasoning", files: chatReasoning, match: []string{`"reasoning_content":"`}, max: 8, str: map[string]string{"reasoning_content": phDelta}, strict: true},
			{kind: "tool_start", files: chatFiles, match: []string{`"tool_calls":[`, `"id":"call_`}, max: 1, after: `"tool_calls":`,
				str: map[string]string{"id": phID, "name": phName}, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "tool_args", files: chatFiles, match: []string{`"tool_calls":[`, `"arguments":"`}, not: []string{`"id":"call_`}, max: 8, after: `"tool_calls":`,
				str: map[string]string{"arguments": phDelta}, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "finish_tool", files: chatFiles, match: []string{`"finish_reason":"tool_calls"`}, max: 1, strict: true},
			{kind: "finish_stop", files: chatFiles, match: []string{`"finish_reason":"stop"`}, max: 1, strict: true},
			{kind: "usage", files: chatFiles, match: []string{`"choices":[]`, `"usage":{`}, max: 1, strict: true},
		},
		pools: []poolSpec{
			{pool: "text", files: chatPoolFiles, match: []string{`"delta":{"content":"`}, key: "content"},
			{pool: "reasoning", files: chatPoolFiles, match: []string{`"reasoning_content":"`}, key: "reasoning_content"},
			{pool: "args", files: chatPoolFiles, match: []string{`"arguments":"`}, not: []string{`"id":"call`}, key: "arguments", after: `"tool_calls":`},
		},
	},
	"messages": {
		kinds: []kindSpec{
			{kind: "message_start", files: msgFiles, event: "message_start", max: 1, strict: true},
			{kind: "ping", files: msgFiles, event: "ping", max: 1, strict: true},
			{kind: "start_thinking", files: msgFiles, event: "content_block_start", match: []string{`"type":"thinking"`}, max: 1, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "thinking", files: msgFiles, event: "content_block_delta", match: []string{`"thinking_delta"`}, max: 8, str: map[string]string{"thinking": phDelta}, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "signature", files: msgFiles, event: "content_block_delta", match: []string{`"signature_delta"`}, max: 1, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "stop", files: msgFiles, event: "content_block_stop", max: 4, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "start_text", files: msgFiles, event: "content_block_start", match: []string{`"type":"text"`}, max: 1, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "text", files: msgFiles, event: "content_block_delta", match: []string{`"text_delta"`}, max: 8, str: map[string]string{"text": phDelta}, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "start_tool", files: msgFiles, event: "content_block_start", match: []string{`"type":"tool_use"`}, max: 1,
				str: map[string]string{"id": phID, "name": phName}, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "args", files: msgFiles, event: "content_block_delta", match: []string{`"input_json_delta"`}, max: 8, str: map[string]string{"partial_json": phDelta}, num: map[string]string{"index": phIndex}, strict: true},
			{kind: "delta_tool", files: msgFiles, event: "message_delta", match: []string{`"tool_use"`}, max: 1, strict: true},
			{kind: "delta_end", files: msgFiles, event: "message_delta", match: []string{`"end_turn"`}, max: 1, strict: true},
			{kind: "message_stop", files: msgFiles, event: "message_stop", max: 1, strict: true},
		},
		pools: []poolSpec{
			{pool: "text", files: msgPoolFiles, match: []string{`"text_delta"`}, key: "text"},
			{pool: "reasoning", files: msgPoolFiles, match: []string{`"thinking_delta"`}, key: "thinking"},
			{pool: "args", files: msgPoolFiles, match: []string{`"input_json_delta"`}, key: "partial_json"},
		},
	},
	"responses": {
		kinds: []kindSpec{
			respKind("created", "response.created", nil, nil),
			respKind("in_progress", "response.in_progress", nil, nil),
			respKind("rs_added", "response.output_item.added", []string{`"type":"reasoning"`}, map[string]string{"id": phItem}),
			respKind("sum_part_added", "response.reasoning_summary_part.added", nil, map[string]string{"item_id": phItem}),
			func() kindSpec {
				k := respKind("sum_delta", "response.reasoning_summary_text.delta", nil, map[string]string{"item_id": phItem, "delta": phDelta})
				k.max = 8
				return k
			}(),
			respKind("sum_text_done", "response.reasoning_summary_text.done", nil, map[string]string{"item_id": phItem, "text": phFull}),
			respKind("sum_part_done", "response.reasoning_summary_part.done", nil, map[string]string{"item_id": phItem, "text": phFull}),
			respKind("rs_done", "response.output_item.done", []string{`"type":"reasoning"`, `"summary_text"`}, map[string]string{"id": phItem, "text": phFull}),
			respKind("msg_added", "response.output_item.added", []string{`"type":"message"`}, map[string]string{"id": phItem}),
			respKind("part_added", "response.content_part.added", nil, map[string]string{"item_id": phItem}),
			func() kindSpec {
				k := respKind("text_delta", "response.output_text.delta", nil, map[string]string{"item_id": phItem, "delta": phDelta})
				k.max = 8
				return k
			}(),
			respKind("text_done", "response.output_text.done", nil, map[string]string{"item_id": phItem, "text": phFull}),
			respKind("part_done", "response.content_part.done", nil, map[string]string{"item_id": phItem, "text": phFull}),
			respKind("msg_done", "response.output_item.done", []string{`"type":"message"`}, map[string]string{"id": phItem, "text": phFull}),
			respKind("fc_added", "response.output_item.added", []string{`"type":"function_call"`}, map[string]string{"id": phItem, "call_id": phID, "name": phName}),
			func() kindSpec {
				k := respKind("args_delta", "response.function_call_arguments.delta", nil, map[string]string{"item_id": phItem, "delta": phDelta})
				k.max = 8
				return k
			}(),
			respKind("args_done", "response.function_call_arguments.done", nil, map[string]string{"item_id": phItem, "arguments": phFull}),
			respKind("fc_done", "response.output_item.done", []string{`"type":"function_call"`}, map[string]string{"id": phItem, "call_id": phID, "name": phName, "arguments": phFull}),
			respKind("completed", "response.completed", nil, nil),
		},
		pools: []poolSpec{
			{pool: "text", files: respPoolFiles, event: "response.output_text.delta", key: "delta"},
			{pool: "reasoning", files: respPoolFiles, event: "response.reasoning_summary_text.delta", key: "delta"},
			{pool: "args", files: respPoolFiles, event: "response.function_call_arguments.delta", key: "delta"},
		},
	},
	"generatecontent": {
		norm: map[string]string{"responseId": "5Y8ka7WDCrTWjMcP2_CR8AQ", "modelVersion": "gemini-3.1-flash-lite"},
		kinds: []kindSpec{
			{kind: "thought", files: gcFiles, match: []string{`"thought": true`, `"text": "`}, not: []string{`"finishReason"`}, max: 4, str: map[string]string{"text": phDelta}, strict: true},
			{kind: "text", files: gcFiles, match: []string{`"text": "`}, not: []string{`"thought"`, `"finishReason"`, `"functionCall"`, `"text": ""`}, max: 8, str: map[string]string{"text": phDelta}, strict: true},
			{kind: "call", files: gcFiles, match: []string{`"functionCall"`}, not: []string{`"finishReason"`}, max: 1,
				str: map[string]string{"name": phName, "id": phID}, obj: map[string]string{"args": phArgs}, strict: true},
			{kind: "finish", files: gcFiles, match: []string{`"finishReason": "STOP"`, `"text": ""`}, max: 1, strict: true},
		},
		pools: []poolSpec{
			{pool: "text", files: gcPoolFiles, match: []string{`"text": "`}, not: []string{`"thought"`, `"functionCall"`}, key: "text"},
			{pool: "reasoning", files: gcPoolFiles, match: []string{`"thought": true`}, key: "text"},
		},
	},
	"converse": {
		frames: true,
		kinds: []kindSpec{
			{kind: "start", files: cvFiles, event: "messageStart", max: 1, strict: true},
			{kind: "reasoning", files: cvFiles, event: "contentBlockDelta", match: []string{`"reasoningContent":{"text"`}, max: 8, str: map[string]string{"text": phDelta}, num: map[string]string{"contentBlockIndex": phIndex}, strict: true},
			{kind: "signature", files: cvFiles, event: "contentBlockDelta", match: []string{`"signature"`}, max: 1, num: map[string]string{"contentBlockIndex": phIndex}, strict: true},
			{kind: "stop", files: cvFiles, event: "contentBlockStop", max: 4, num: map[string]string{"contentBlockIndex": phIndex}, strict: true},
			{kind: "text", files: cvFiles, event: "contentBlockDelta", match: []string{`"delta":{"text"`}, max: 8, str: map[string]string{"text": phDelta}, num: map[string]string{"contentBlockIndex": phIndex}, strict: true},
			{kind: "tool_start", files: cvFiles, event: "contentBlockStart", match: []string{`"toolUse"`}, max: 1,
				str: map[string]string{"toolUseId": phID, "name": phName}, num: map[string]string{"contentBlockIndex": phIndex}, strict: true},
			{kind: "args", files: cvFiles, event: "contentBlockDelta", match: []string{`"toolUse":{"input"`}, max: 8, str: map[string]string{"input": phDelta}, num: map[string]string{"contentBlockIndex": phIndex}, strict: true},
			{kind: "stop_tool", files: cvFiles, event: "messageStop", match: []string{`tool_use`}, max: 1, strict: true},
			{kind: "stop_end", files: cvFiles, event: "messageStop", match: []string{`end_turn`}, max: 1, strict: true},
			{kind: "metadata", files: cvFiles, event: "metadata", max: 1, strict: true},
		},
		pools: []poolSpec{
			{pool: "text", files: cvPoolFiles, event: "contentBlockDelta", match: []string{`"delta":{"text"`}, key: "text"},
			{pool: "reasoning", files: cvPoolFiles, event: "contentBlockDelta", match: []string{`"reasoningContent":{"text"`}, key: "text"},
			{pool: "args", files: cvPoolFiles, event: "contentBlockDelta", match: []string{`"toolUse":{"input"`}, key: "input"},
		},
	},
	// invoke is Anthropic Messages wrapped in Bedrock eventstream chunk
	// frames; only the frame padding comes from here.
	"invoke": {
		frames: true,
		pools:  []poolSpec{{pool: "pad", files: []string{"v2/bedrock/*"}, event: "chunk", key: "p"}},
	},
}

type cassetteFile struct {
	path   string
	events []Event
}

func loadFiles(t *testing.T, globs []string, frames bool) []cassetteFile {
	t.Helper()
	var out []cassetteFile
	seen := map[string]bool{}
	for _, g := range globs {
		paths, err := filepath.Glob(filepath.Join(cassettes, g))
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(paths)
		for _, p := range paths {
			if seen[p] || !strings.HasSuffix(p, ".json") {
				continue
			}
			seen[p] = true
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			var is []struct {
				Response struct {
					Code   int    `json:"code"`
					Body   string `json:"body"`
					Body64 []byte `json:"body_base64"`
				} `json:"response"`
			}
			if err := json.Unmarshal(b, &is); err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			rel, _ := filepath.Rel(cassettes, p)
			// Slash-separated so recorded.json is identical on Windows.
			cf := cassetteFile{path: filepath.ToSlash(rel)}
			for _, in := range is {
				if in.Response.Code != 200 {
					continue
				}
				if frames {
					cf.events = append(cf.events, readFrames(t, in.Response.Body64)...)
				} else {
					cf.events = append(cf.events, readSSE(in.Response.Body)...)
				}
			}
			out = append(out, cf)
		}
	}
	return out
}

func readSSE(body string) []Event {
	var out []Event
	body = strings.ReplaceAll(body, "\r\n", "\n")
	for blk := range strings.SplitSeq(body, "\n\n") {
		var e Event
		for line := range strings.SplitSeq(blk, "\n") {
			if v, ok := strings.CutPrefix(line, "event:"); ok {
				e.Name = strings.TrimSpace(v)
			} else if v, ok := strings.CutPrefix(line, "data:"); ok {
				e.Data = strings.TrimPrefix(v, " ")
			}
		}
		if e.Data != "" && e.Data != "[DONE]" && strings.HasPrefix(e.Data, "{") {
			out = append(out, e)
		}
	}
	return out
}

func readFrames(t *testing.T, b []byte) []Event {
	var out []Event
	for len(b) >= 16 {
		total := binary.BigEndian.Uint32(b)
		hlen := binary.BigEndian.Uint32(b[4:])
		h, p := b[12:12+hlen], b[12+hlen:total-4]
		var e Event
		for len(h) > 0 {
			n := int(h[0])
			name := string(h[1 : 1+n])
			h = h[1+n:]
			if h[0] != 7 {
				t.Fatalf("eventstream header type %d", h[0])
			}
			l := int(binary.BigEndian.Uint16(h[1:]))
			if name == ":event-type" {
				e.Name = string(h[3 : 3+l])
			}
			h = h[3+l:]
		}
		e.Data = string(p)
		out = append(out, e)
		b = b[total:]
	}
	return out
}

func matches(e Event, event string, match, not []string) bool {
	if event != "" && e.Name != event {
		return false
	}
	for _, m := range match {
		if !strings.Contains(e.Data, m) {
			return false
		}
	}
	for _, m := range not {
		if strings.Contains(e.Data, m) {
			return false
		}
	}
	return true
}

// valueSpan finds the value of key in s ("key": then optional spaces) and
// returns its byte range; strings span their contents, without quotes.
func valueSpan(s, key string, from int) (start, end int, ok bool) {
	needle := `"` + key + `":`
	for {
		i := strings.Index(s[from:], needle)
		if i < 0 {
			return 0, 0, false
		}
		j := from + i + len(needle)
		for j < len(s) && s[j] == ' ' {
			j++
		}
		if j >= len(s) {
			return 0, 0, false
		}
		switch c := s[j]; {
		case c == '"':
			k := j + 1
			for k < len(s) && s[k] != '"' {
				if s[k] == '\\' {
					k++
				}
				k++
			}
			return j + 1, k, true
		case c == '{':
			depth := 0
			for k := j; k < len(s); k++ {
				switch s[k] {
				case '"':
					for k++; s[k] != '"'; k++ {
						if s[k] == '\\' {
							k++
						}
					}
				case '{':
					depth++
				case '}':
					depth--
					if depth == 0 {
						return j, k + 1, true
					}
				}
			}
			return 0, 0, false
		case c == '-' || c >= '0' && c <= '9':
			k := j
			for k < len(s) && (s[k] == '-' || s[k] >= '0' && s[k] <= '9') {
				k++
			}
			return j, k, true
		}
		from = j
	}
}

func substitute(s string, sub map[string]string, from int) string {
	for key, ph := range sub {
		pos := from
		for {
			a, b, ok := valueSpan(s, key, pos)
			if !ok {
				break
			}
			s = s[:a] + ph + s[b:]
			pos = a + len(ph)
		}
	}
	return s
}

func template(k kindSpec, e Event) Event {
	from := 0
	if k.after != "" {
		from = strings.Index(e.Data, k.after)
	}
	e.Data = substitute(e.Data, k.str, from)
	e.Data = substitute(e.Data, k.num, from)
	e.Data = substitute(e.Data, k.obj, from)
	return e
}

func generate(t *testing.T) map[string]*apiRecord {
	out := map[string]*apiRecord{}
	for api, as := range specs {
		r := &apiRecord{Templates: map[string][]Event{}, Pools: map[string][]string{}, Sources: map[string][]string{}}
		for _, k := range as.kinds {
			for _, f := range loadFiles(t, k.files, as.frames) {
				for _, e := range f.events {
					if len(r.Templates[k.kind]) >= k.max {
						break
					}
					if !matches(e, k.event, k.match, k.not) {
						continue
					}
					tm := normalize(as, template(k, e))
					if slices.Contains(r.Templates[k.kind], tm) {
						continue
					}
					r.Templates[k.kind] = append(r.Templates[k.kind], tm)
					if !slices.Contains(r.Sources[k.kind], f.path) {
						r.Sources[k.kind] = append(r.Sources[k.kind], f.path)
					}
				}
			}
			if k.strict && len(r.Templates[k.kind]) == 0 {
				t.Fatalf("%s: no recording has kind %s", api, k.kind)
			}
		}
		for _, p := range as.pools {
			for _, f := range loadFiles(t, p.files, as.frames) {
				for _, e := range f.events {
					if !matches(e, p.event, p.match, p.not) {
						continue
					}
					from := 0
					if p.after != "" {
						from = strings.Index(e.Data, p.after)
					}
					a, b, ok := valueSpan(e.Data, p.key, from)
					if !ok || a == b {
						continue
					}
					var s string
					if err := json.Unmarshal([]byte(`"`+e.Data[a:b]+`"`), &s); err != nil {
						t.Fatalf("%s: %v", f.path, err)
					}
					r.Pools[p.pool] = append(r.Pools[p.pool], s)
					if !slices.Contains(r.Sources["pool:"+p.pool], f.path) {
						r.Sources["pool:"+p.pool] = append(r.Sources["pool:"+p.pool], f.path)
					}
				}
			}
			if len(r.Pools[p.pool]) == 0 {
				t.Fatalf("%s: empty pool %s", api, p.pool)
			}
		}
		out[api] = r
	}
	return out
}

// TestRecorded regenerates recorded.json with -update and otherwise
// checks that it matches the cassettes.
func TestRecorded(t *testing.T) {
	b, err := json.Marshal(generate(t), json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	if err := (*jsontext.Value)(&b).Indent(); err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if *update {
		if err := os.WriteFile("recorded.json", b, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !bytes.Equal(b, recordedJSON) {
		t.Fatal("recorded.json is stale: go test ./internal/benchfixture -run TestRecorded -update")
	}
	for api, r := range generate(t) {
		for pool, xs := range r.Pools {
			t.Log(fmt.Sprintf("%s %s: %d recorded deltas", api, pool, len(xs)))
		}
	}
}

func normalize(as apiSpec, e Event) Event {
	if len(as.norm) == 0 {
		return e
	}
	end := len(e.Data)
	if as.normBefore != "" {
		if i := strings.Index(e.Data, as.normBefore); i >= 0 {
			end = i
		}
	}
	e.Data = substitute(e.Data[:end], as.norm, 0) + e.Data[end:]
	return e
}
