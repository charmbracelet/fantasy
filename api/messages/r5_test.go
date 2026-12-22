package messages

import (
	"encoding/json/jsontext"
	"regexp"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// toolTurns is a history of one assistant turn and its results per group
// of tool-call IDs.
func toolTurns(groups ...[]string) *fantasy.Request {
	r := &fantasy.Request{Model: "claude-x", Messages: []fantasy.Message{fantasy.User("hi")}}
	for _, ids := range groups {
		call, result := fantasy.Message{Role: fantasy.RoleAssistant}, fantasy.Message{Role: fantasy.RoleTool}
		for _, id := range ids {
			call.Parts = append(call.Parts, fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: "f", Input: jsontext.Value("{}")}})
			result.Parts = append(result.Parts, fantasy.Part{Kind: fantasy.PartToolResult, ToolResult: &fantasy.ToolResult{CallID: id, Name: "f", Parts: []fantasy.Part{fantasy.TextPart("r")}}})
		}
		r.Messages = append(r.Messages, call, result)
	}
	return r
}

// wireToolIDs are the tool_use and tool_result IDs r goes out with.
func wireToolIDs(t *testing.T, r *fantasy.Request) (uses, results []string) {
	t.Helper()
	for _, m := range encodeReq(t, r)["messages"].([]any) {
		blocks, _ := m.(map[string]any)["content"].([]any)
		for _, b := range blocks {
			switch b := b.(map[string]any); b["type"] {
			case BlockToolUse:
				uses = append(uses, b["id"].(string))
			case BlockToolResult:
				results = append(results, b["tool_use_id"].(string))
			}
		}
	}
	return uses, results
}

// TestForeignToolCallIDs: IDs another API issued (Kimi's functions.add:0)
// go out in the characters this one takes, distinct ones staying distinct
// and each result keeping its call.
func TestForeignToolCallIDs(t *testing.T) {
	valid := regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	long := strings.Repeat("x.", 60)
	for _, ids := range [][]string{
		{"functions.add:0", "functions.multiply:1"},
		{"a.b", "a_b"},
		{"a_b", "a.b", "a:b", "a b"},
		{long + "1", long + "2"},
		{"é", "日本", "\xff"},
	} {
		uses, results := wireToolIDs(t, toolTurns(ids))
		if len(uses) != len(ids) || len(results) != len(ids) {
			t.Fatalf("%q: calls %q results %q", ids, uses, results)
		}
		seen := map[string]string{}
		for i, id := range ids {
			got := uses[i]
			if !valid.MatchString(got) {
				t.Errorf("%q goes out as %q", id, got)
			}
			if results[i] != got {
				t.Errorf("%q: call %q, result %q", id, got, results[i])
			}
			if valid.MatchString(id) && got != id {
				t.Errorf("valid ID %q changed to %q", id, got)
			}
			if prev, dup := seen[got]; dup {
				t.Errorf("%q and %q both go out as %q", prev, id, got)
			}
			seen[got] = id
		}
		// Even an ID equal to one that conversion made up stays apart.
		if again, _ := wireToolIDs(t, toolTurns([]string{ids[0], uses[0]})); ids[0] != uses[0] && again[0] == again[1] {
			t.Errorf("%q and %q both go out as %q", ids[0], uses[0], again[0])
		}
	}
}

// TestToolCallIDsKeepPrefix: a later turn does not change how an earlier
// ID goes out, which would miss the prompt cache.
func TestToolCallIDsKeepPrefix(t *testing.T) {
	before, _ := wireToolIDs(t, toolTurns([]string{"a.b"}))
	after, _ := wireToolIDs(t, toolTurns([]string{"a.b"}, []string{"a_b", "a:b"}))
	if len(before) != 1 || len(after) != 3 || before[0] != after[0] {
		t.Fatalf("before %q, after %q", before, after)
	}
}

// TestServerFinishUnknown: a finish of no known reason is not reported as a
// turn that ended well.
func TestServerFinishUnknown(t *testing.T) {
	text := fantasy.TextPart("hi")
	body, err := EncodeResponse(&fantasy.Response{Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{text}}, Finish: fantasy.FinishUnknown}, EncodeOptions{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"stop_reason":"unknown"`) {
		t.Errorf("body %s", body)
	}
	if got := gather(t, serverEvents(t, body, false, "m")); got.Finish != fantasy.FinishUnknown || got.Text() != "hi" {
		t.Errorf("reply reads back as %v %q", got.Finish, got.Text())
	}
	_, again := serverStream(t, []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "msg_1", Model: "m"}},
		{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Delta: "hi"},
		{Kind: fantasy.EventPartEnd, Part: &text},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishUnknown},
	}, EncodeOptions{})
	if got := gather(t, again); got.Finish != fantasy.FinishUnknown || got.Text() != "hi" {
		t.Errorf("stream reads back as %v %q", got.Finish, got.Text())
	}
}
