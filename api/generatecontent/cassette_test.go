package generatecontent

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
)

// v1Cassettes are the AI Studio recordings from fantasy v1 (Vertex ones
// are left for the Vertex adapter).
func v1Cassettes(t testing.TB) []string {
	var out []string
	for _, g := range []string{"TestGoogleCommon", "TestGoogleThinking", "TestGoogleObjectGeneration"} {
		files, _ := filepath.Glob("../../testdata/cassettes/" + g + "/*/*.json")
		for _, f := range files {
			if !strings.Contains(f, "vertex") {
				out = append(out, f)
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("no cassettes")
	}
	return out
}

// oracle is what a response must turn into, read from the recorded body
// with reflective decoding into generic values, independent of the
// package's decoder and stream.
type oracle struct {
	text, thoughts string
	calls          []string // name + compact args
	sigs           []string // base64, in order
	finish         fantasy.FinishReason
	usage          fantasy.Usage
	model, id      string
}

func readOracle(t *testing.T, in *cassette.Interaction) oracle {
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
	var o oracle
	var reason string
	var u map[string]any
	for _, c := range chunks {
		o.model, _ = c["modelVersion"].(string)
		o.id, _ = c["responseId"].(string)
		if m, ok := c["usageMetadata"].(map[string]any); ok {
			u = m
		}
		cands, _ := c["candidates"].([]any)
		if len(cands) == 0 {
			continue
		}
		cand := cands[0].(map[string]any)
		if r, ok := cand["finishReason"].(string); ok {
			reason = r
		}
		content, _ := cand["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, p := range parts {
			p := p.(map[string]any)
			if s, ok := p["thoughtSignature"].(string); ok {
				o.sigs = append(o.sigs, s)
			}
			text, _ := p["text"].(string)
			switch {
			case p["functionCall"] != nil:
				fc := p["functionCall"].(map[string]any)
				args, _ := json.Marshal(fc["args"], json.Deterministic(true))
				o.calls = append(o.calls, fc["name"].(string)+string(args))
			case p["thought"] == true:
				o.thoughts += text
			default:
				o.text += text
			}
		}
	}
	n := func(k string) int64 { f, _ := u[k].(float64); return int64(f) }
	prompt, cand, thoughts, total := n("promptTokenCount")+n("toolUsePromptTokenCount"), n("candidatesTokenCount"), n("thoughtsTokenCount"), n("totalTokenCount")
	o.usage = fantasy.Usage{InputTokens: prompt, CacheReadTokens: n("cachedContentTokenCount"), OutputTokens: cand, ReasoningTokens: thoughts}
	if prompt+cand+thoughts == total {
		o.usage.OutputTokens += thoughts
	}
	o.finish = map[string]fantasy.FinishReason{"STOP": fantasy.FinishStop, "MAX_TOKENS": fantasy.FinishLength}[reason]
	if len(o.calls) > 0 {
		o.finish = fantasy.FinishToolCalls
	}
	return o
}

// TestV1Cassettes replays every v1 AI Studio response through the client
// and checks the collected result against the oracle.
func TestV1Cassettes(t *testing.T) {
	for _, path := range v1Cassettes(t) {
		is, err := cassette.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		name, _ := filepath.Rel("../../testdata/cassettes", path)
		t.Run(name, func(t *testing.T) {
			model := filepath.Base(filepath.Dir(path))
			for i := range is {
				want := readOracle(t, &is[i])
				c := New("k")
				c.Transport.HTTP = &http.Client{Transport: cassette.NewReplayer(is[i : i+1])}
				req := fantasy.Request{Model: model, Messages: []fantasy.Message{fantasy.User("hi")}}
				r, err := fantasy.Generate(t.Context(), checked(t, c), &req)
				if err != nil {
					t.Fatalf("interaction %d: %v", i, err)
				}
				var text, thoughts string
				var calls, sigs []string
				for _, p := range r.Message.Parts {
					switch p.Kind {
					case fantasy.PartText:
						text += p.Text
					case fantasy.PartReasoning:
						thoughts += p.Reasoning.Text
						if len(p.Reasoning.Signature) > 0 {
							sigs = append(sigs, base64.StdEncoding.EncodeToString(p.Reasoning.Signature))
						}
						if p.Reasoning.Producer != "generatecontent:"+model {
							t.Errorf("producer %q", p.Reasoning.Producer)
						}
					case fantasy.PartToolCall:
						v := jsontext.Value(bytes.Clone(p.ToolCall.Input))
						_ = v.Canonicalize()
						calls = append(calls, p.ToolCall.Name+string(v))
						if p.ToolCall.ID == "" || p.ToolCall.Invalid {
							t.Errorf("call %+v", p.ToolCall)
						}
					default:
						t.Errorf("unexpected %v part", p.Kind)
					}
				}
				got := oracle{text: text, thoughts: thoughts, calls: calls, sigs: sigs, finish: r.Finish, usage: r.Usage, model: r.Info.Model, id: r.Info.ID}
				if a, b := dump(got), dump(want); a != b {
					t.Errorf("interaction %d:\n got %s\nwant %s", i, a, b)
				}
			}
		})
	}
}

func dump(o oracle) string {
	b, _ := json.Marshal(map[string]any{"text": o.text, "thoughts": o.thoughts, "calls": o.calls, "sigs": o.sigs,
		"finish": o.finish.String(), "usage": o.usage, "model": o.model, "id": o.id}, json.Deterministic(true))
	return string(b)
}
