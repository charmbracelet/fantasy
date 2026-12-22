package converse

import (
	"encoding/json/v2"
	"maps"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
)

// serverCassettes are the recorded Converse interactions under
// testdata/cassettes and testdata/cassettes/v2: each request body and its
// response.
func serverCassettes(t *testing.T) []struct {
	file         string
	interactions []cassette.Interaction
} {
	t.Helper()
	var out []struct {
		file         string
		interactions []cassette.Interaction
	}
	for _, glob := range []string{"../../testdata/cassettes/*/*/*.json", "../../testdata/cassettes/v2/*/*.json"} {
		files, err := filepath.Glob(glob)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			is, err := cassette.Load(file)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, struct {
				file         string
				interactions []cassette.Interaction
			}{file, is})
		}
	}
	return out
}

// isConverse reports whether a recorded request went to the Converse path,
// and the model of its URL segment.
func isConverse(in *cassette.Interaction) (string, bool) {
	i := strings.Index(in.Request.URL, "/model/")
	if i < 0 {
		return "", false
	}
	rest := in.Request.URL[i+len("/model/"):]
	id, method, ok := strings.Cut(rest, "/converse")
	if !ok {
		return "", false
	}
	model, err := url.PathUnescape(id)
	if err != nil {
		return "", false
	}
	return model, method == "" || method == "-stream"
}

// serverRequestLosses are the differences between a recorded request and
// what the client sends for the request DecodeRequest makes of it. Each
// has its reason; TestServerRequestCassettes pins the recorded bodies with
// them, so any other difference fails it. None changes what the model is
// asked, called with, or answered, so a gateway need not care.
var serverRequestLosses = map[string]struct {
	reason string
	pin    func(body map[string]any) bool // rewrites a recorded body as the client sends it; reports whether it applied
}{
	"toolChoice-auto": {
		"toolChoice auto is the default, which the client leaves out so models without toolChoice support keep working",
		func(body map[string]any) bool { return deleteChoice(body, map[string]any{"auto": map[string]any{}}) },
	},
	"toolResult-status-success": {
		"a toolResult status of success is the default; the client sends status only for a failed result",
		func(body map[string]any) bool {
			applied := false
			for _, m := range members(body["messages"]) {
				for _, b := range members(m["content"]) {
					if r, ok := b["toolResult"].(map[string]any); ok && r["status"] == "success" {
						delete(r, "status")
						applied = true
					}
				}
			}
			return applied
		},
	},
	"empty-text": {
		"an empty text block carries nothing and the API rejects it; the client leaves it out",
		func(body map[string]any) bool {
			applied := false
			for _, m := range members(body["messages"]) {
				kept := m["content"].([]any)[:0]
				for _, b := range members(m["content"]) {
					if len(b) == 1 && b["text"] == "" {
						applied = true
						continue
					}
					kept = append(kept, b)
				}
				m["content"] = kept
			}
			return applied
		},
	},
	"empty-inferenceConfig": {
		"an inferenceConfig with no setting carries nothing; the client leaves it out",
		func(body map[string]any) bool {
			c, ok := body["inferenceConfig"].(map[string]any)
			if !ok {
				return false
			}
			for _, v := range c {
				if v != nil {
					return false
				}
			}
			delete(body, "inferenceConfig")
			return true
		},
	},
	"merged-turns": {
		"consecutive messages of one role merge into one turn, as Converse requires alternation",
		mergeTurns,
	},
}

// deleteChoice removes toolChoice from toolConfig when it equals want.
func deleteChoice(body map[string]any, want any) bool {
	tc, _ := body["toolConfig"].(map[string]any)
	if v, ok := tc["toolChoice"]; ok && reflect.DeepEqual(v, want) {
		delete(tc, "toolChoice")
		return true
	}
	return false
}

func members(v any) []map[string]any {
	var out []map[string]any
	for _, e := range any(v).([]any) {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// mergeTurns joins consecutive messages of one role into one.
func mergeTurns(body map[string]any) bool {
	var msgs []any
	applied := false
	for _, m := range body["messages"].([]any) {
		if n := len(msgs); n > 0 {
			prev, _ := msgs[n-1].(map[string]any)
			cur, _ := m.(map[string]any)
			if prev["role"] == cur["role"] {
				content, _ := prev["content"].([]any)
				next, _ := cur["content"].([]any)
				prev["content"] = append(content, next...)
				applied = true
				continue
			}
		}
		msgs = append(msgs, m)
	}
	if applied {
		body["messages"] = msgs
	}
	return applied
}

// encodeWire is the JSON the client sends for req.
func encodeWire(t *testing.T, req *fantasy.Request) []byte {
	t.Helper()
	wire, err := NewRequest(req, nil)
	if err != nil {
		t.Fatalf("accepted request does not re-encode: %v\nrequest %+v", err, req)
	}
	b, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("wire encoding failed: %v", err)
	}
	return b
}

// TestServerRequestCassettes decodes every recorded Converse request, with
// the model of its URL path, and re-encodes it through the client: the
// recorded body, with the pinned losses applied, must equal the re-encoded
// one. Converse carries its model in the path, so a body DecodeRequest
// reads without one is refused with the reason (TestDecodeRequestNeedsModel).
func TestServerRequestCassettes(t *testing.T) {
	var total int
	losses := map[string]int{}
	for _, c := range serverCassettes(t) {
		for i := range c.interactions {
			in := &c.interactions[i]
			model, ok := isConverse(in)
			if !ok {
				continue
			}
			total++
			req, err := decodeReq(model, []byte(in.Request.Body))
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
	if total != 104 {
		t.Fatalf("got %d Converse requests, want 104", total)
	}
	for _, name := range []string{"toolChoice-auto", "toolResult-status-success", "empty-text", "empty-inferenceConfig", "merged-turns"} {
		t.Logf("%d requests: %s (%s)", losses[name], name, serverRequestLosses[name].reason)
	}
	t.Logf("decoded and re-encoded %d recorded requests", total)
}

// TestDecodeRequestNeedsModel: Converse carries its model in the URL path,
// so a body without a modelId is refused rather than decoded with reasoning
// marked for no model, which no request could replay.
func TestDecodeRequestNeedsModel(t *testing.T) {
	// The path's model is the one the request was routed and authorized by:
	// a modelId in the body never overrides it.
	if req := decode(t, claude, `{"modelId":"other","messages":[{"role":"user","content":[{"text":"hi"}]}]}`); req.Model != claude {
		t.Errorf("body modelId overrode the path: model %q", req.Model)
	}
	checkInvalid(t, `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`, "modelId")
	if req, err := decodeReq("", []byte(`{"modelId":"us.anthropic.claude-haiku-4-5-20251001-v1:0","messages":[{"role":"user","content":[{"text":"hi"}]}]}`)); err != nil {
		t.Fatal(err)
	} else if req.Model != "us.anthropic.claude-haiku-4-5-20251001-v1:0" {
		t.Errorf("model %q", req.Model)
	}
}
