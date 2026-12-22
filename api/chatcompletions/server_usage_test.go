package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

func TestServerStreamUsageExtra(t *testing.T) {
	var out bytes.Buffer
	extra := map[string]jsontext.Value{
		"cost":      jsontext.Value(`{"usd":0.01,"hypercredits":2}`),
		"remaining": jsontext.Value(`{"hypercredits":100}`),
	}
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x", Usage: UsageTrailing, Created: 1700000000, UsageExtra: usageExtra(extra)})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 3, OutputTokens: 4, CostUSD: 0.01}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	var usageChunk []byte
	for _, ev := range strings.Split(out.String(), "\n\n") {
		if data, ok := strings.CutPrefix(ev, "data: "); ok && strings.Contains(data, `"usage"`) {
			usageChunk = []byte(data)
		}
	}
	if usageChunk == nil {
		t.Fatalf("no usage chunk in:\n%s", out.String())
	}
	if !jsontext.Value(usageChunk).IsValid() {
		t.Fatalf("invalid JSON (duplicate member?): %s", usageChunk)
	}
	if n := bytes.Count(usageChunk, []byte(`"cost"`)); n != 1 {
		t.Fatalf("cost written %d times: %s", n, usageChunk)
	}
	var chunk struct {
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal(usageChunk, &chunk); err != nil {
		t.Fatal(err)
	}
	cost, ok := chunk.Usage["cost"].(map[string]any)
	if !ok || cost["usd"] != 0.01 || cost["hypercredits"] != float64(2) {
		t.Fatalf("usage.cost = %#v", chunk.Usage["cost"])
	}
	remaining, ok := chunk.Usage["remaining"].(map[string]any)
	if !ok || remaining["hypercredits"] != float64(100) {
		t.Fatalf("usage.remaining = %#v", chunk.Usage["remaining"])
	}
}

// usageExtra is an EncodeOptions.UsageExtra that ignores the usage.
func usageExtra(m map[string]jsontext.Value) func(fantasy.Usage) map[string]jsontext.Value {
	return func(fantasy.Usage) map[string]jsontext.Value { return m }
}

// TestServerStreamUsageOnFinish: with UsageOnFinish the usage
// object (UsageExtra included) rides on the finish chunk and no trailing
// choices:[] chunk is written; with UsageTrailing it is on that chunk.
func TestServerStreamUsageOnFinish(t *testing.T) {
	extra := map[string]jsontext.Value{
		"cost":      jsontext.Value(`{"usd":0.01,"hypercredits":2}`),
		"remaining": jsontext.Value(`{"hypercredits":100}`),
	}
	encode := func(opts EncodeOptions) (chunks []string, wire []byte) {
		var out bytes.Buffer
		opts.ID = "x"
		e := NewStreamEncoder(&out, opts)
		if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
			t.Fatal(err)
		}
		sendAll(t, e, openPart(0, fantasy.PartText), fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "hi"}, textEnd(0, "hi"))
		if err := e.Event(fantasy.Event{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 3, OutputTokens: 4, CostUSD: 0.01}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
			t.Fatal(err)
		}
		for _, frame := range strings.Split(out.String(), "\n\n") {
			if data, ok := strings.CutPrefix(frame, "data: "); ok && data != "[DONE]" {
				chunks = append(chunks, data)
			}
		}
		return chunks, out.Bytes()
	}
	// UsageOnFinish: usage is on the finish chunk, no trailing one.
	chunks, wire := encode(EncodeOptions{Usage: UsageOnFinish, UsageExtra: usageExtra(extra)})
	if !strings.HasSuffix(string(wire), "data: [DONE]\n\n") {
		t.Fatalf("stream does not end in DONE: %q", wire)
	}
	var finishChunk string
	usageChunks := 0
	for _, c := range chunks {
		if bytes.Contains([]byte(c), []byte(`"usage"`)) {
			usageChunks++
		}
		if bytes.Contains([]byte(c), []byte(`"finish_reason":"stop"`)) {
			finishChunk = c
		}
		if bytes.Contains([]byte(c), []byte(`"choices":[]`)) {
			t.Errorf("trailing empty-choices chunk written:\n%s", c)
		}
	}
	if finishChunk == "" {
		t.Fatalf("no finish chunk in:\n%s", wire)
	}
	if usageChunks != 1 || !bytes.Contains([]byte(finishChunk), []byte(`"usage"`)) {
		t.Fatalf("usage not on the finish chunk (usage chunks %d):\n%s", usageChunks, wire)
	}
	if !jsontext.Value(finishChunk).IsValid() {
		t.Fatalf("invalid JSON (duplicate member?): %s", finishChunk)
	}
	var chunk struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal([]byte(finishChunk), &chunk); err != nil {
		t.Fatal(err)
	}
	if len(chunk.Choices) != 1 || chunk.Choices[0].FinishReason != "stop" {
		t.Fatalf("finish chunk choices = %+v", chunk.Choices)
	}
	if chunk.Usage["prompt_tokens"] != float64(3) || chunk.Usage["completion_tokens"] != float64(4) || chunk.Usage["total_tokens"] != float64(7) {
		t.Fatalf("usage counts = %#v", chunk.Usage)
	}
	if cost, ok := chunk.Usage["cost"].(map[string]any); !ok || cost["usd"] != 0.01 || cost["hypercredits"] != float64(2) {
		t.Fatalf("usage.cost = %#v", chunk.Usage["cost"])
	}
	if remaining, ok := chunk.Usage["remaining"].(map[string]any); !ok || remaining["hypercredits"] != float64(100) {
		t.Fatalf("usage.remaining = %#v", chunk.Usage["remaining"])
	}
	// The client reads the usage off the finish chunk.
	if r := collectServerEvents(t, serverEvents(t, wire, true, "m")); r.Usage.InputTokens != 3 || r.Usage.OutputTokens != 4 {
		t.Fatalf("client read usage %+v", r.Usage)
	}
	// UsageTrailing writes the standard trailing choices:[] usage chunk.
	chunks, wire = encode(EncodeOptions{Usage: UsageTrailing, UsageExtra: usageExtra(extra)})
	if len(chunks) != 4 {
		t.Fatalf("chunks = %d, want 4 (role, delta, finish, usage):\n%s", len(chunks), wire)
	}
	if bytes.Contains([]byte(chunks[2]), []byte(`"usage"`)) || !bytes.Contains([]byte(chunks[3]), []byte(`"choices":[]`)) || !bytes.Contains([]byte(chunks[3]), []byte(`"usage"`)) {
		t.Fatalf("wanted usage on the trailing empty-choices chunk:\n%s", wire)
	}
}
