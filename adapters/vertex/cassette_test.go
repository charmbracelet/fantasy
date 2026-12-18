package vertex_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/vertex"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/providertest"
)

// capture keeps each request's URL and headers before the replayer.
type capture struct {
	next http.RoundTripper
	mu   sync.Mutex
	reqs []*http.Request
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.reqs = append(c.reqs, r)
	c.mu.Unlock()
	return c.next.RoundTrip(r)
}

// target is what a recorded URL names.
type target struct{ project, location, publisher, model string }

func parseTarget(t *testing.T, raw string) target {
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	// /v1beta1/projects/P/locations/L/publishers/X/models/M:method
	s := strings.Split(u.Path, "/")[1:]
	if len(s) != 9 || s[1] != "projects" || s[3] != "locations" || s[5] != "publishers" {
		t.Fatalf("unexpected recorded path %s", u.Path)
	}
	m, _, _ := strings.Cut(s[8], ":")
	return target{s[2], s[4], s[6], m}
}

// streamURL is the recorded URL as the client sends it: always streaming.
func streamURL(raw string) string {
	raw = strings.Replace(raw, ":generateContent", ":streamGenerateContent?alt=sse", 1)
	return strings.Replace(raw, ":rawPredict", ":streamRawPredict", 1)
}

func vertexCassettes(t *testing.T) []string {
	var out []string
	for _, g := range []string{"TestGoogleVertexObjectGeneration/*/*.json", "TestGoogleCommon/vertex-*/*.json"} {
		fs, _ := filepath.Glob("../../testdata/cassettes/" + g)
		out = append(out, fs...)
	}
	if len(out) < 28 {
		t.Fatalf("found %d Vertex cassettes", len(out))
	}
	return out
}

// TestV1Cassettes replays v1's Vertex recordings turn by turn: each request
// must match the recorded URL and body (up to known v1/v2 encoding
// differences unrelated to Vertex), and each reply must collect to what an
// independent reading of the recorded body says.
func TestV1Cassettes(t *testing.T) {
	for _, path := range vertexCassettes(t) {
		name, _ := filepath.Rel("../../testdata/cassettes", path)
		t.Run(name, func(t *testing.T) {
			is, err := cassette.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			tg := parseTarget(t, is[0].Request.URL)
			claude := tg.publisher == "anthropic"
			cp := &capture{next: cassette.NewReplayer(is)}
			var m fantasy.Model
			if claude {
				c := vertex.NewAnthropic(tg.project, tg.location, static("tok"))
				c.HTTP = &http.Client{Transport: cp}
				m = c
			} else {
				c := vertex.NewGemini(tg.project, tg.location, static("tok"))
				c.HTTP = &http.Client{Transport: cp}
				m = c
			}
			req := firstRequest(t, []byte(is[0].Request.Body), claude)
			req.Model = tg.model
			for i := range is {
				r, err := fantasy.Generate(t.Context(), m, &req)
				if err != nil {
					t.Fatalf("turn %d: %v", i, err)
				}
				sent := cp.reqs[i]
				if got, want := sent.URL.String(), streamURL(is[i].Request.URL); got != want {
					t.Errorf("turn %d url\n got %s\nwant %s", i, got, want)
				}
				if a := sent.Header.Get("Authorization"); a != "Bearer tok" {
					t.Errorf("turn %d authorization %q", i, a)
				}
				body, _ := cp.next.(*cassette.Replayer)
				for _, d := range providertest.BodyDiff(normalize(t, body.Sent[i], claude, false), normalize(t, []byte(is[i].Request.Body), claude, true)) {
					t.Errorf("turn %d body: %s", i, d)
				}
				want := readReply(t, &is[i], claude)
				if got := summarize(r, tg.model, claude); got != want {
					t.Errorf("turn %d reply\n got %s\nwant %s", i, got, want)
				}
				req.Messages = append(req.Messages, r.Message)
				if i+1 < len(is) {
					req.Messages = append(req.Messages, toolResults(t, []byte(is[i+1].Request.Body), r.Message, claude))
				}
			}
		})
	}
}

type geminiBody struct {
	Contents []struct {
		Parts []struct {
			Text             string `json:"text"`
			FunctionResponse *struct {
				Name     string `json:"name"`
				Response struct {
					Result string `json:"result"`
				} `json:"response"`
			} `json:"functionResponse"`
		} `json:"parts"`
	} `json:"contents"`
	SystemInstruction *struct {
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	} `json:"systemInstruction"`
	GenerationConfig struct {
		MaxOutputTokens    int            `json:"maxOutputTokens"`
		ResponseJSONSchema jsontext.Value `json:"responseJsonSchema"`
	} `json:"generationConfig"`
	Tools []struct {
		FunctionDeclarations []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			Parameters  map[string]any `json:"parameters"`
		} `json:"functionDeclarations"`
	} `json:"tools"`
}

type claudeBody struct {
	MaxTokens int `json:"max_tokens"`
	Messages  []struct {
		Content []struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			ToolUseID string `json:"tool_use_id"`
			Content   []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"content"`
	} `json:"messages"`
	System []struct {
		Text string `json:"text"`
	} `json:"system"`
	Tools []struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		InputSchema jsontext.Value `json:"input_schema"`
	} `json:"tools"`
	ToolChoice *struct {
		Type string `json:"type"`
		Name string `json:"name"`
	} `json:"tool_choice"`
}

// firstRequest rebuilds the fantasy request v1 made from its first body.
func firstRequest(t *testing.T, b []byte, claude bool) fantasy.Request {
	var req fantasy.Request
	if claude {
		var w claudeBody
		if err := json.Unmarshal(b, &w); err != nil {
			t.Fatal(err)
		}
		req.MaxTokens = w.MaxTokens
		req.Messages = []fantasy.Message{fantasy.User(w.Messages[0].Content[0].Text)}
		for _, s := range w.System {
			req.System = append(req.System, fantasy.TextPart(s.Text))
		}
		for _, tl := range w.Tools {
			req.Tools = append(req.Tools, fantasy.ToolSpec{Name: tl.Name, Description: tl.Description, Schema: tl.InputSchema})
		}
		if w.ToolChoice != nil && w.ToolChoice.Type == "tool" {
			req.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: w.ToolChoice.Name}
		}
		return req
	}
	var w geminiBody
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	req.MaxTokens = w.GenerationConfig.MaxOutputTokens
	req.Messages = []fantasy.Message{fantasy.User(w.Contents[0].Parts[0].Text)}
	if w.SystemInstruction != nil {
		req.System = []fantasy.Part{fantasy.TextPart(w.SystemInstruction.Parts[0].Text)}
	}
	if len(w.GenerationConfig.ResponseJSONSchema) > 0 {
		req.Output = &fantasy.OutputSchema{Schema: w.GenerationConfig.ResponseJSONSchema}
	}
	for _, tl := range w.Tools {
		for _, f := range tl.FunctionDeclarations {
			s, _ := json.Marshal(lowerTypes(f.Parameters))
			req.Tools = append(req.Tools, fantasy.ToolSpec{Name: f.Name, Description: f.Description, Schema: s})
		}
	}
	return req
}

// lowerTypes turns genai's OpenAPI types (STRING) back into JSON Schema.
func lowerTypes(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if s, ok := x.(string); ok && k == "type" {
				v[k] = strings.ToLower(s)
			} else {
				v[k] = lowerTypes(x)
			}
		}
	case []any:
		for i := range v {
			v[i] = lowerTypes(v[i])
		}
	}
	return v
}

// toolResults builds the tool message v1 sent next, pairing the recorded
// results with the calls the client just returned, in order.
func toolResults(t *testing.T, next []byte, reply fantasy.Message, claude bool) fantasy.Message {
	var texts []string
	if claude {
		var w claudeBody
		if err := json.Unmarshal(next, &w); err != nil {
			t.Fatal(err)
		}
		for _, c := range w.Messages[len(w.Messages)-1].Content {
			if c.Type == "tool_result" {
				texts = append(texts, c.Content[0].Text)
			}
		}
	} else {
		var w geminiBody
		if err := json.Unmarshal(next, &w); err != nil {
			t.Fatal(err)
		}
		for _, p := range w.Contents[len(w.Contents)-1].Parts {
			if p.FunctionResponse != nil {
				texts = append(texts, p.FunctionResponse.Response.Result)
			}
		}
	}
	calls := reply.ToolCalls()
	if len(calls) != len(texts) {
		t.Fatalf("%d calls, %d recorded results", len(calls), len(texts))
	}
	msg := fantasy.Message{Role: fantasy.RoleTool}
	for i, c := range calls {
		msg.Parts = append(msg.Parts, fantasy.ToolResultPart(fantasy.ToolResult{CallID: c.ID, Name: c.Name, Parts: []fantasy.Part{fantasy.TextPart(texts[i])}}))
	}
	return msg
}

// normalize drops what v1 and v2 encode differently for reasons that have
// nothing to do with Vertex, so the rest compares exactly.
func normalize(t *testing.T, b []byte, claude, recorded bool) []byte {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	if claude {
		delete(m, "stream") // v2 always streams
		if tc, ok := m["tool_choice"].(map[string]any); ok && tc["disable_parallel_tool_use"] == false {
			delete(tc, "disable_parallel_tool_use") // v1 sent the default
		}
	} else {
		// v1 sent OpenAPI parameters and an explicit AUTO mode; v2 sends
		// parametersJsonSchema and the default.
		delete(m, "tools")
		if tc, ok := m["toolConfig"].(map[string]any); ok && recorded {
			if fc, _ := tc["functionCallingConfig"].(map[string]any); fc["mode"] == "AUTO" {
				delete(m, "toolConfig")
			}
		}
		if si, ok := m["systemInstruction"].(map[string]any); ok {
			delete(si, "role") // v1 sent "user"; the API ignores it
		}
		walk(m, func(o map[string]any) {
			if fr, ok := o["functionResponse"].(map[string]any); ok && recorded {
				if r, ok := fr["response"].(map[string]any); ok && r["result"] != nil {
					fr["response"] = map[string]any{"output": r["result"]} // v1's key
				}
			}
		})
	}
	out, _ := json.Marshal(m, json.Deterministic(true))
	return out
}

func walk(v any, f func(map[string]any)) {
	switch v := v.(type) {
	case map[string]any:
		f(v)
		for _, x := range v {
			walk(x, f)
		}
	case []any:
		for _, x := range v {
			walk(x, f)
		}
	}
}

// reply is a collected response, reduced to what a recording determines.
type reply struct {
	ID, Model, Text, Thoughts, Finish string
	Calls, Sigs                       []string
	Usage                             fantasy.Usage
}

func (r reply) String() string {
	b, _ := json.Marshal(r, json.Deterministic(true))
	return string(b)
}

func summarize(r *fantasy.Response, model string, claude bool) string {
	out := reply{ID: r.Info.ID, Model: r.Info.Model, Finish: r.Finish.String(), Usage: r.Usage}
	api := "generatecontent:"
	if claude {
		api = "messages:"
	}
	for _, p := range r.Message.Parts {
		switch p.Kind {
		case fantasy.PartText:
			out.Text += p.Text
		case fantasy.PartReasoning:
			out.Thoughts += p.Reasoning.Text
			if len(p.Reasoning.Signature) > 0 {
				out.Sigs = append(out.Sigs, base64.StdEncoding.EncodeToString(p.Reasoning.Signature))
			}
			if p.Reasoning.Producer != api+model {
				out.Thoughts += " [producer " + p.Reasoning.Producer + "]"
			}
		case fantasy.PartToolCall:
			v := jsontext.Value(bytes.Clone(p.ToolCall.Input))
			_ = v.Canonicalize()
			out.Calls = append(out.Calls, p.ToolCall.Name+string(v))
			if p.ToolCall.ID == "" {
				out.Calls = append(out.Calls, "[no id]")
			}
		}
	}
	return out.String()
}

// readReply reads the recorded response with generic decoding, apart
// from the package decoders.
func readReply(t *testing.T, in *cassette.Interaction, claude bool) string {
	var chunks []map[string]any
	body := in.ResponseBody()
	if in.IsStream() {
		for line := range strings.SplitSeq(string(body), "\n") {
			if d, ok := strings.CutPrefix(strings.TrimSpace(line), "data: "); ok {
				var m map[string]any
				if err := json.Unmarshal([]byte(d), &m); err != nil {
					t.Fatal(err)
				}
				chunks = append(chunks, m)
			}
		}
	} else {
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatal(err)
		}
		chunks = append(chunks, m)
	}
	if claude {
		return claudeReply(chunks, in.IsStream()).String()
	}
	return geminiReply(t, chunks).String()
}

func num(m map[string]any, k string) int64 { f, _ := m[k].(float64); return int64(f) }

func canon(v any) string {
	b, _ := json.Marshal(v, json.Deterministic(true))
	return string(b)
}

func geminiReply(t *testing.T, chunks []map[string]any) reply {
	var r reply
	var u map[string]any
	reason := ""
	for _, c := range chunks {
		r.Model, _ = c["modelVersion"].(string)
		r.ID, _ = c["responseId"].(string)
		if m, ok := c["usageMetadata"].(map[string]any); ok {
			u = m
		}
		cands, _ := c["candidates"].([]any)
		if len(cands) == 0 {
			continue
		}
		cand := cands[0].(map[string]any)
		if s, ok := cand["finishReason"].(string); ok {
			reason = s
		}
		content, _ := cand["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, p := range parts {
			p := p.(map[string]any)
			if s, ok := p["thoughtSignature"].(string); ok {
				r.Sigs = append(r.Sigs, s)
			}
			text, _ := p["text"].(string)
			switch {
			case p["functionCall"] != nil:
				fc := p["functionCall"].(map[string]any)
				r.Calls = append(r.Calls, fc["name"].(string)+canon(fc["args"]))
			case p["thought"] == true:
				r.Thoughts += text
			default:
				r.Text += text
			}
		}
	}
	// Every Vertex recording reports thoughts apart from candidates
	// (prompt + candidates + thoughts == total), so output adds them.
	prompt, cand, thoughts := num(u, "promptTokenCount")+num(u, "toolUsePromptTokenCount"), num(u, "candidatesTokenCount"), num(u, "thoughtsTokenCount")
	if prompt+cand+thoughts != num(u, "totalTokenCount") {
		t.Errorf("usage is not disjoint: %v", u)
	}
	r.Usage = fantasy.Usage{InputTokens: prompt, CacheReadTokens: num(u, "cachedContentTokenCount"), OutputTokens: cand + thoughts, ReasoningTokens: thoughts}
	r.Finish = map[string]string{"STOP": "stop", "MAX_TOKENS": "length"}[reason]
	if len(r.Calls) > 0 {
		r.Finish = "tool_calls"
	}
	return r
}

func claudeReply(chunks []map[string]any, stream bool) reply {
	var r reply
	var msg map[string]any
	var usage map[string]any
	var stop string
	inputs := map[int]string{}
	var order []int
	names := map[int]string{}
	if !stream {
		msg = chunks[0]
		usage, _ = msg["usage"].(map[string]any)
		stop, _ = msg["stop_reason"].(string)
		for i, b := range msg["content"].([]any) {
			b := b.(map[string]any)
			switch b["type"] {
			case "text":
				r.Text += b["text"].(string)
			case "tool_use":
				order = append(order, i)
				names[i] = b["name"].(string)
				inputs[i] = canon(b["input"])
			}
		}
	} else {
		out := map[string]any{}
		for _, c := range chunks {
			idx := int(num(c, "index"))
			switch c["type"] {
			case "message_start":
				msg = c["message"].(map[string]any)
				usage, _ = msg["usage"].(map[string]any)
			case "content_block_start":
				if b := c["content_block"].(map[string]any); b["type"] == "tool_use" {
					order = append(order, idx)
					names[idx] = b["name"].(string)
				}
			case "content_block_delta":
				d := c["delta"].(map[string]any)
				switch d["type"] {
				case "text_delta":
					r.Text += d["text"].(string)
				case "input_json_delta":
					inputs[idx] += d["partial_json"].(string)
				}
			case "message_delta":
				stop, _ = c["delta"].(map[string]any)["stop_reason"].(string)
				out, _ = c["usage"].(map[string]any)
			}
		}
		usage["output_tokens"] = out["output_tokens"]
		for _, i := range order {
			var v any
			_ = json.Unmarshal([]byte(inputs[i]), &v)
			inputs[i] = canon(v)
		}
	}
	for _, i := range order {
		r.Calls = append(r.Calls, names[i]+inputs[i])
	}
	r.ID, _ = msg["id"].(string)
	r.Model, _ = msg["model"].(string)
	cr, cw := num(usage, "cache_read_input_tokens"), num(usage, "cache_creation_input_tokens")
	r.Usage = fantasy.Usage{InputTokens: num(usage, "input_tokens") + cr + cw, CacheReadTokens: cr, CacheWriteTokens: cw, OutputTokens: num(usage, "output_tokens")}
	r.Finish = map[string]string{"end_turn": "stop", "tool_use": "tool_calls", "max_tokens": "length"}[stop]
	return r
}
