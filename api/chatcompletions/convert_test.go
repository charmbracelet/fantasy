package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
)

func encodeString(t *testing.T, r *Request) string {
	t.Helper()
	b, err := appendRequest(nil, r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNewRequest(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G'}
	own := &fantasy.Reasoning{Text: "mine", Producer: "chatcompletions:m"}
	foreign := &fantasy.Reasoning{Text: "theirs", Signature: []byte("sig"), Producer: "messages:claude"}
	req := &fantasy.Request{
		Model:     "m",
		System:    []fantasy.Part{fantasy.TextPart("be brief")},
		MaxTokens: 100,
		Messages: []fantasy.Message{
			{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.TextPart("look"), fantasy.FilePart("image/png", png), {Kind: fantasy.PartFile, File: &fantasy.File{MediaType: "image/jpeg", URL: "https://x/y.jpg"}}}},
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
				{Kind: fantasy.PartReasoning, Reasoning: own},
				{Kind: fantasy.PartReasoning, Reasoning: foreign},
				fantasy.TextPart("ok"),
				fantasy.ToolCallPart(fantasy.ToolCall{ID: "c1", Name: "shot", Input: jsontext.Value(`{"a":1}`)}),
				fantasy.ToolCallPart(fantasy.ToolCall{ID: "c2", Name: "noargs"}),
			}},
			{Role: fantasy.RoleTool, Parts: []fantasy.Part{
				fantasy.ToolResultPart(fantasy.ToolResult{CallID: "c1", Parts: []fantasy.Part{fantasy.FilePart("image/png", png)}}),
				fantasy.ToolResultPart(fantasy.ToolResult{CallID: "c2", Parts: []fantasy.Part{fantasy.TextPart("a"), fantasy.TextPart("b")}, IsError: true}),
			}},
			fantasy.User("next"),
		},
		Tools:      []fantasy.ToolSpec{{Name: "shot", Description: "d", Schema: jsontext.Value(`{"type":"object","$defs":{"x":{}}}`)}},
		ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "shot"},
		Reasoning:  &fantasy.ReasoningConfig{Effort: fantasy.EffortMax},
		Output:     &fantasy.OutputSchema{Schema: jsontext.Value(`{"type":"object"}`)},
		Stop:       []string{"END"},
	}
	extra := map[string]jsontext.Value{"max_tokens": jsontext.Value(`7`), "top_k": jsontext.Value(`3`)}
	r, err := NewRequest(req, &Options{Extra: extra})
	if err != nil {
		t.Fatal(err)
	}
	got := encodeString(t, r)
	want := `{"model":"m","messages":[` +
		`{"role":"system","content":"be brief"},` +
		`{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw=="}},{"type":"image_url","image_url":{"url":"https://x/y.jpg"}}]},` +
		`{"role":"assistant","content":"ok","reasoning_content":"mine","tool_calls":[{"id":"c1","type":"function","function":{"name":"shot","arguments":"{\"a\":1}"}},{"id":"c2","type":"function","function":{"name":"noargs","arguments":"{}"}}]},` +
		`{"role":"tool","content":"The tool returned files; see the following user message.","tool_call_id":"c1"},` +
		`{"role":"tool","content":"a\nb","tool_call_id":"c2"},` +
		`{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw=="}}]},` +
		`{"role":"user","content":"next"}],` +
		`"tools":[{"type":"function","function":{"name":"shot","description":"d","parameters":{"type":"object","$defs":{"x":{}}}}}],` +
		`"tool_choice":{"type":"function","function":{"name":"shot"}},` +
		`"stop":["END"],"reasoning_effort":"xhigh",` +
		`"response_format":{"type":"json_schema","json_schema":{"name":"response","schema":{"type":"object"}}},` +
		`"max_tokens":7,"top_k":3}`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}

	// Foreign reasoning replays only on request; max tokens field switches.
	req.ParallelToolCalls = new(false)
	r, err = NewRequest(req, &Options{ReplayReasoning: true, MaxCompletionTokens: true, StrictTools: new(true), User: "u"})
	if err != nil {
		t.Fatal(err)
	}
	got = encodeString(t, r)
	for _, s := range []string{`"reasoning_content":"mine\ntheirs"`, `"max_completion_tokens":100`, `"parallel_tool_calls":false`, `"strict":true`, `"user":"u"`} {
		if !strings.Contains(got, s) {
			t.Errorf("missing %s in %s", s, got)
		}
	}
	if strings.Contains(got, `"max_tokens":100`) {
		t.Error("max_tokens sent with MaxCompletionTokens")
	}
}

func TestNewRequestChoicesAndErrors(t *testing.T) {
	tool := []fantasy.ToolSpec{{Name: "t", Schema: jsontext.Value(`{}`)}}
	for mode, want := range map[fantasy.ToolChoiceMode]string{fantasy.ToolAuto: `"auto"`, fantasy.ToolNone: `"none"`, fantasy.ToolRequired: `"required"`} {
		r, _ := NewRequest(&fantasy.Request{Model: "m", Tools: tool, ToolChoice: fantasy.ToolChoice{Mode: mode}}, nil)
		if got := encodeString(t, r); !strings.Contains(got, `"tool_choice":`+want) {
			t.Errorf("%v: %s", mode, got)
		}
	}
	r, _ := NewRequest(&fantasy.Request{Model: "m", ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolRequired}}, nil)
	if got := encodeString(t, r); strings.Contains(got, "tool_choice") {
		t.Errorf("tool_choice without tools: %s", got)
	}
	bad := []fantasy.Request{
		{System: []fantasy.Part{fantasy.FilePart("image/png", nil)}},
		{Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.FilePart("application/zip", []byte("x"))}}}},
		{Messages: []fantasy.Message{{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.TextPart("x")}}}},
		{Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.FilePart("image/png", nil)}}}},
	}
	for i := range bad {
		if _, err := NewRequest(&bad[i], nil); fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
			t.Errorf("%d: %v", i, err)
		}
	}
}

func TestFileParts(t *testing.T) {
	for mt, want := range map[string]string{
		"audio/wav":       `{"type":"input_audio","input_audio":{"data":"aGk=","format":"wav"}}`,
		"audio/mpeg":      `{"type":"input_audio","input_audio":{"data":"aGk=","format":"mp3"}}`,
		"application/pdf": `{"type":"file","file":{"file_data":"data:application/pdf;base64,aGk=","filename":"document.pdf"}}`,
		"text/markdown":   `{"type":"text","text":"hi"}`,
	} {
		p, err := filePart(&fantasy.File{MediaType: mt, Data: []byte("hi")})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(&p)
		if string(b) != want {
			t.Errorf("%s: %s", mt, b)
		}
	}
}

// TestWireRoundTrip decodes with reflection (as a server would) and
// re-encodes with the hand-written encoder.
func TestWireRoundTrip(t *testing.T) {
	in := `{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":[{"type":"text","text":"x","cache_control":{"type":"ephemeral"}}],"x_meta":1},{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"},"extra_content":{"google":{"thought_signature":"s"}}}]},{"role":"tool","content":"r","tool_call_id":"a"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"},"strict":false}}],"tool_choice":{"type":"function","function":{"name":"f"}},"stop":"END","temperature":0.5,"seed":3,"stream":true,"stream_options":{"include_usage":true},"response_format":{"type":"json_schema","json_schema":{"name":"n","schema":{},"strict":true}},"provider":{"order":["a"]}}`
	var r Request
	if err := json.Unmarshal([]byte(in), &r); err != nil {
		t.Fatal(err)
	}
	if r.ToolChoice.Function != "f" || len(r.Stop) != 1 || r.Messages[1].Content.Parts[0].Extra["cache_control"] == nil || r.Extra["provider"] == nil {
		t.Fatalf("decoded %+v", r)
	}
	out := encodeString(t, &r)
	want := strings.Replace(strings.Replace(in, `"content":null,`, ``, 1), `"stop":"END"`, `"stop":["END"]`, 1)
	if !sameJSON(out, want) {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	// json.Marshal reaches the same fast path.
	b, err := json.Marshal(&r)
	if err != nil || string(b) != out {
		t.Errorf("json.Marshal differs: %v\n%s", err, b)
	}
	var e ErrorResponse
	if err := json.Unmarshal([]byte(`{"error":{"message":"m","code":429,"param":null}}`), &e); err != nil || e.Error.Code != "429" || e.Error.Message != "m" {
		t.Errorf("error response %+v %v", e, err)
	}
	var c Chunk
	if err := json.Unmarshal([]byte(`{"id":"i","choices":[{"index":0,"delta":{"content":"x","reasoning_details":[1]},"logprobs":null}],"x_groq":{"id":"q"}}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.Choices[0].Delta.Content != "x" || c.Extra["x_groq"] == nil || c.Choices[0].Delta.Extra["reasoning_details"] == nil {
		t.Errorf("chunk %+v", c)
	}
}

// isIntKind reports an integer kind, the one place the scanner enforces
// types (TestScannerIntegers).
func isIntKind(k reflect.Kind) bool {
	return k >= reflect.Int && k <= reflect.Uintptr
}

// isWhole reports whether v is a number whose value is an integer, however
// it is written.
func isWhole(v jsontext.Value) bool {
	if v.Kind() != '0' {
		return false
	}
	r, ok := new(big.Rat).SetString(string(v))
	return ok && r.IsInt()
}

var lenient = []jsontext.Options{jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)}

// chunkView strips methods so json.Unmarshal decodes reflectively, giving
// an independent reference for the hand-written decoder.
type chunkView Chunk

func FuzzChunkDecoder(f *testing.F) {
	for _, s := range []string{
		`{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi\n\u00e9"},"finish_reason":null}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{}"}}]}}]}`,
		`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7,"prompt_tokens_details":{"cached_tokens":1},"completion_tokens_details":{"reasoning_tokens":1}}}`,
		`{"error":{"message":"m","type":"t","code":502,"param":"p"}}`,
		`{"error":"boom"}`,
		`{"error":["quota"]}`,
		`{"error":429}`,
		`{"choices":[{"delta":{"tool_calls":{"index":0,"id":"a"}}}]}`,
		`{"choices":[{"delta":null}],"usage":null}`,
		`{"choices":[{"delta":{"reasoning":"r","reasoning_content":"c","reasoning_text":"t","refusal":"no"}}]}`,
		`{"provider":"P","choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":"x"}]}}],"usage":{"cost":1.25e-5,"cost_details":{"upstream_inference_cost":null}}}`,
		`{"created":1e3,"choices":[{"index":0.0,"delta":{"content":"x"}}],"usage":{"prompt_tokens":10.0,"completion_tokens":1.5e1}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var d ChunkDecoder
		var c Chunk
		herr := d.Decode(data, &c)
		// A second decode into the reused chunk must give the same result.
		var c2 Chunk
		herr2 := d.Decode(data, &c2)
		if (herr == nil) != (herr2 == nil) {
			t.Fatalf("decode not repeatable: %v vs %v", herr, herr2)
		}
		// Syntax, one direction: the scanner never accepts what jsontext
		// finds malformed. The other direction cannot be judged by validity
		// alone, since the scanner also enforces types ({"usage":
		// {"prompt_tokens":{}}} is valid JSON and not an integer); the
		// reflective decode below, with the same options, is the oracle
		// for that.
		if herr == nil && bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte("{")) && !jsontext.Value(data).IsValid(lenient...) {
			t.Fatalf("scanner accepted what jsontext finds malformed: %q", data)
		}
		var ref chunkView
		rerr := json.Unmarshal(data, &ref, lenient...)
		// Both directions, with the scanner's documented exceptions.
		//
		//  - Past maxDepth (deliberately a tenth of jsontext's cap) the
		//    scanner fails with errDepth; see TestDepthLimitIsIntentional.
		//  - A top-level value that is not an object is errNotObject: the
		//    stream skips such frames, and the reference reads null as a
		//    zero Chunk.
		//  - A value of the wrong kind for a string, float, object or array
		//    field reads as that field's zero value, or is skipped (see
		//    scanner.str, firstElem, usageValue): a keepalive-grade server
		//    quirk is not worth losing a stream over. The reference rejects
		//    these with a json.SemanticError; so a hand decoder that accepts
		//    what the reference rejects must be explained by exactly that.
		//    A syntax error, or a mismatch on an integer field, is never
		//    excused (a string "index" read as 0 would merge choices), save
		//    a whole number written as a float (10.0, 1e3).
		//
		// The reverse is never excused: what the reference decodes, the
		// scanner decodes.
		if errors.Is(herr, errDepth) || errors.Is(herr, errNotObject) {
			return
		}
		if herr != nil && rerr == nil {
			t.Fatalf("hand err=%v, but the reference decodes %q", herr, data)
		}
		if herr == nil && rerr != nil {
			var se *json.SemanticError
			if !errors.As(rerr, &se) || se.GoType == nil || isIntKind(se.GoType.Kind()) && !isWhole(se.JSONValue) {
				t.Fatalf("hand accepts what the reference rejects (%v), not excused by a non-integer type mismatch: %q", rerr, data)
			}
			return
		}
		if herr != nil {
			return
		}
		// Unknown members keep their names, repaired like jsontext's.
		var dx ChunkDecoder
		dx.KeepExtra = true
		var cx Chunk
		if err := dx.Decode(data, &cx); err != nil {
			t.Fatal(err)
		}
		for k := range ref.Extra {
			if _, ok := cx.Extra[k]; !ok {
				t.Fatalf("extra %q: hand has %v", k, slices.Collect(maps.Keys(cx.Extra)))
			}
		}
		// Member sees the same top-level unknown members, with their values.
		seen := map[string]bool{}
		dm := ChunkDecoder{Member: func(in any, name, value []byte) error {
			if _, top := in.(*Chunk); top {
				if !jsontext.Value(value).IsValid(lenient...) {
					t.Fatalf("member %q value %q is not one JSON value", name, value)
				}
				seen[string(name)] = true
			}
			return nil
		}}
		var cm Chunk
		if err := dm.Decode(data, &cm); err != nil {
			t.Fatal(err)
		}
		if len(seen) != len(ref.Extra) {
			t.Fatalf("member saw %v, reference extra %v", slices.Collect(maps.Keys(seen)), slices.Collect(maps.Keys(ref.Extra)))
		}
		r := Chunk(ref)
		if c.ID != r.ID || c.Model != r.Model || len(c.Choices) != len(r.Choices) {
			t.Fatalf("hand %+v\nref %+v", c, r)
		}
		for i := range c.Choices {
			a, b := c.Choices[i], r.Choices[i]
			if a.Index != b.Index || a.FinishReason != b.FinishReason || a.Delta.Content != b.Delta.Content || a.Delta.thinking() != b.Delta.thinking() || len(a.Delta.ToolCalls) != len(b.Delta.ToolCalls) {
				t.Fatalf("choice %d: hand %+v\nref %+v", i, a, b)
			}
			for j := range a.Delta.ToolCalls {
				x, y := a.Delta.ToolCalls[j], b.Delta.ToolCalls[j]
				if x.ID != y.ID || x.Function != y.Function || (x.Index == nil) != (y.Index == nil) || x.Index != nil && *x.Index != *y.Index {
					t.Fatalf("tool call: hand %+v\nref %+v", x, y)
				}
			}
		}
		if (c.Usage == nil) != (r.Usage == nil) || c.Usage != nil && (c.Usage.PromptTokens != r.Usage.PromptTokens || c.Usage.CompletionTokensDetails != r.Usage.CompletionTokensDetails || c.Usage.PromptTokensDetails != r.Usage.PromptTokensDetails || c.Usage.Cost != r.Usage.Cost) {
			t.Fatalf("usage: hand %+v ref %+v", c.Usage, r.Usage)
		}
	})
}

// FuzzStream feeds each input line as a chunk and checks the stream
// contract holds whatever arrives.
func FuzzStream(f *testing.F) {
	f.Add([]byte(`{"choices":[{"delta":{"reasoning":"r","content":"a","tool_calls":[{"function":{"name":"f","arguments":"{"}}]}}]}` + "\n" + `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"stop"}]}`))
	f.Add([]byte(`{"choices":[{"delta":{"tool_calls":[{"id":"a","function":{"name":"f"}},{"id":"a","function":{"arguments":"{}"}}]}}]}` + "\n" + `{"error":{"code":500}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var body strings.Builder
		for line := range strings.SplitSeq(string(data), "\n") {
			body.WriteString("data: " + line + "\n\n")
		}
		var items []item
		for ev, err := range events(sse.NewReader(strings.NewReader(body.String())), "m", nil, false) {
			items = append(items, item{ev, err})
			if err != nil {
				if fantasy.KindOf(err) == fantasy.ErrUnknown && !strings.Contains(err.Error(), "malformed") && !strings.Contains(err.Error(), "chatcompletions") {
					t.Fatalf("unclassified error %v", err)
				}
				break
			}
		}
		checkContract(t, items)
		for _, it := range items {
			if tc := it.ev.Part; it.ev.Kind == fantasy.EventPartEnd && tc.ToolCall != nil {
				in, invalid := tc.ToolCall.Input, tc.ToolCall.Invalid
				if !in.IsValid() || invalid != (in.Kind() == '"') {
					t.Fatalf("tool input %q invalid=%v", in, invalid)
				}
				if back := wireArguments(tc.ToolCall); invalid && strings.TrimSpace(back) != "" && back != "{}" {
					if want, _ := jsontext.AppendUnquote(nil, in); string(want) != back {
						t.Fatalf("wireArguments %q, want %q", back, want)
					}
				}
			}
		}
	})
}

// TestEffortScale pins every fantasy.Effort to its wire level, so a new
// level cannot fall through to the default unnoticed.
func TestEffortScale(t *testing.T) {
	want := map[fantasy.Effort]string{
		fantasy.EffortAuto:    "",
		fantasy.EffortNone:    "none",
		fantasy.EffortMinimal: "minimal",
		fantasy.EffortLow:     "low",
		fantasy.EffortMedium:  "medium",
		fantasy.EffortHigh:    "high",
		fantasy.EffortXHigh:   "xhigh",
		fantasy.EffortMax:     "xhigh",
	}
	for e := fantasy.EffortAuto; e <= fantasy.EffortMax; e++ {
		w, ok := want[e]
		if !ok {
			t.Fatalf("effort %d has no expectation", e)
		}
		if got := effort(e); got != w {
			t.Errorf("effort %d: %v, want %v", e, got, w)
		}
	}
}
