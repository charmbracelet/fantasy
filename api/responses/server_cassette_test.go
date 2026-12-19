package responses

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
)

// serverCassettes are the recorded Responses interactions under
// testdata/cassettes and testdata/cassettes/v2: each request body and its
// response.
func serverCassettes(t *testing.T) []struct {
	file         string
	interactions []cassette.Interaction
} {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "*", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	more, err := filepath.Glob(filepath.Join("..", "..", "testdata", "cassettes", "v2", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out []struct {
		file         string
		interactions []cassette.Interaction
	}
	for _, file := range append(files, more...) {
		is, err := cassette.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, struct {
			file         string
			interactions []cassette.Interaction
		}{file, is})
	}
	return out
}

// Pinned losses in the neutral request/client representation: what
// changes between a recorded request and what the client sends for the
// request DecodeRequest makes of it. Each has its reason; TestServerRequest
// Cassettes pins the recorded bodies with them, so any other difference
// fails it. Each is harmless to a gateway: none changes what the model is
// asked, called with, or answered.
var serverRequestLosses = map[string]struct {
	reason string
	pin    func(body map[string]any) bool // rewrites a recorded body as the client sends it; reports whether it applied
}{
	"hoisted-instructions": {
		"system and developer message items join Request.System, which the client sends as instructions ahead of input: their place in the item list is not kept",
		pinSystem,
	},
	"item-id": {
		"a function_call item's id is kept as ToolCall.ItemID and never replayed: the API assigns item ids itself and matches results by call_id",
		pinMember("id", ItemFunctionCall),
	},
	"item-status": {
		"an item's status is response bookkeeping that a request carries nothing of; an incomplete call stays Invalid",
		pinMember("status", ItemMessage, ItemFunctionCall, ItemFunctionCallOutput, ItemReasoning),
	},
	"reasoning-text": {
		"a reasoning item's content reasoning_text decodes to Reasoning.Text and re-encodes as summary_text: a loss only for a server that replays the raw content field",
		pinReasoningText,
	},
}

// pinSystem moves system and developer message items out of input, into
// instructions.
func pinSystem(body map[string]any) bool {
	items, _ := body["input"].([]any)
	var kept, system []any
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && (m["role"] == "system" || m["role"] == "developer") && (m["type"] == "message" || m["type"] == nil) {
			system = append(system, contentText(m["content"]))
			continue
		}
		kept = append(kept, it)
	}
	if len(system) == 0 {
		return false
	}
	ins, _ := body["instructions"].(string)
	if ins != "" {
		system = append([]any{ins}, system...)
	}
	body["instructions"] = strings.Join(strs(system), "\n\n")
	body["input"] = kept
	return true
}

// pinReasoningText rewrites a reasoning item's reasoning_text content as
// summary_text, which is how the client replays it.
func pinReasoningText(body map[string]any) bool {
	items, _ := body["input"].([]any)
	applied := false
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m == nil || typeOf(m) != ItemReasoning {
			continue
		}
		parts, _ := m["content"].([]any)
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			if pm != nil && pm["type"] == PartReasoningText {
				pm["type"] = PartSummaryText
				applied = true
			}
		}
	}
	return applied
}

// pinMember removes member name from items of one of types; "incomplete"
// stays on a function_call, since it is what makes the call Invalid.
func pinMember(name string, types ...string) func(map[string]any) bool {
	return func(body map[string]any) bool {
		items, _ := body["input"].([]any)
		applied := false
		for _, it := range items {
			m, _ := it.(map[string]any)
			if m == nil || !slices.Contains(types, typeOf(m)) || name == "status" && m["status"] == "incomplete" {
				continue
			}
			if _, ok := m[name]; ok {
				delete(m, name)
				applied = true
			}
		}
		return applied
	}
}

// contentText is a message item's text, however its content was sent.
func contentText(c any) string {
	if s, ok := c.(string); ok {
		return s
	}
	var out []string
	for _, p := range any(c).([]any) {
		if m, _ := p.(map[string]any); m != nil {
			if t, ok := m["text"].(string); ok && t != "" {
				out = append(out, t)
			}
		}
	}
	return strings.Join(out, "")
}

// typeOf is an item's type, "" when it has none.
func typeOf(m map[string]any) string {
	t, _ := m["type"].(string)
	return t
}

func strs(v []any) []string {
	out := make([]string, len(v))
	for i, s := range v {
		out[i] = any(s).(string)
	}
	return out
}

// TestServerRequestCassettes decodes every recorded Responses request and
// re-encodes it through the client: the recorded body, with the pinned
// losses applied, must equal the re-encoded one.
func TestServerRequestCassettes(t *testing.T) {
	var total int
	losses := map[string]int{}
	for _, c := range serverCassettes(t) {
		for i := range c.interactions {
			in := &c.interactions[i]
			if !strings.HasSuffix(in.Request.URL, DefaultPath) {
				continue
			}
			total++
			req, err := DecodeRequest([]byte(in.Request.Body))
			if err != nil {
				t.Errorf("%s interaction %d: DecodeRequest: %v\n%s", c.file, i, err, in.Request.Body)
				continue
			}
			got := encodeWire(t, req)
			var want map[string]any
			if err := json.Unmarshal([]byte(in.Request.Body), &want); err != nil {
				t.Fatalf("%s: %v", c.file, err)
			}
			for _, name := range slices.Sorted(maps.Keys(serverRequestLosses)) {
				if serverRequestLosses[name].pin(want) {
					losses[name]++
				}
			}
			pinned, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			for _, diff := range cassette.BodyDiff(got, pinned) {
				t.Errorf("unpinned request difference: %s interaction %d: %s\nsent %s", c.file, i, diff, got)
			}
		}
	}
	if total != 136 {
		t.Fatalf("got %d responses requests, want 136", total)
	}
	for _, name := range slices.Sorted(maps.Keys(serverRequestLosses)) {
		t.Logf("%d requests: %s (%s)", losses[name], name, serverRequestLosses[name].reason)
	}
	t.Logf("decoded and re-encoded %d recorded requests", total)
}

// TestServerResponseCassettes re-encodes every recorded reply: the v2
// client reads the recording into events, the server encoder writes those
// events back, and the client reads the result into the same events.
func TestServerResponseCassettes(t *testing.T) {
	var streamed, whole int
	for _, c := range serverCassettes(t) {
		for i := range c.interactions {
			in := &c.interactions[i]
			if !strings.HasSuffix(in.Request.URL, DefaultPath) || in.Response.Code < 200 || in.Response.Code >= 300 {
				continue
			}
			req, err := DecodeRequest([]byte(in.Request.Body))
			if err != nil {
				t.Fatalf("%s interaction %d: %v", c.file, i, err)
			}
			body := in.ResponseBody()
			streamedBody := in.IsStream() || bytes.HasPrefix(body, []byte("event:")) || bytes.Contains(body, []byte("\ndata:"))
			want := serverEvents(t, body, streamedBody, req.Model)
			t.Run(fmt.Sprintf("%s interaction %d", c.file, i), func(t *testing.T) {
				var id string
				for _, ev := range want {
					if ev.Kind == fantasy.EventStart && ev.Info != nil {
						id = ev.Info.ID
					}
				}
				if streamedBody {
					streamed++
					_, got := encodeEvents(t, want, StreamOptions{ID: id, Model: req.Model})
					// delta by delta: a stream's deltas are the encoder's input
					checkEvents(t, want, got, true)
					return
				}
				whole++
				encoded, err := EncodeResponse(gather(t, want))
				if err != nil {
					t.Fatal(err)
				}
				checkEvents(t, want, serverEvents(t, encoded, false, req.Model), false)
			})
		}
	}
	if streamed != 90 || whole != 38 {
		t.Fatalf("got %d streamed and %d whole replies, want 90 and 38", streamed, whole)
	}
	t.Logf("re-encoded %d streamed and %d whole recorded replies", streamed, whole)
}
