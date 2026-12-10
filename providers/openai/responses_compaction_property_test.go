package openai

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy"
	"pgregory.net/rapid"
)

// These are property tests, run with rapid. Each test draws many inputs
// and checks a rule that must hold for every one of them. On a failure
// rapid prints the smallest input it could find that breaks the rule.

// propValue is any JSON value, nested up to depth levels.
func propValue(t *rapid.T, depth int) any {
	kinds := 4
	if depth > 0 {
		kinds = 6
	}
	switch rapid.IntRange(0, kinds-1).Draw(t, "kind") {
	case 0:
		return rapid.String().Draw(t, "string")
	case 1:
		return float64(rapid.IntRange(-1_000_000, 1_000_000).Draw(t, "number"))
	case 2:
		return rapid.Bool().Draw(t, "bool")
	case 3:
		return nil
	case 4:
		list := make([]any, rapid.IntRange(0, 3).Draw(t, "length"))
		for i := range list {
			list[i] = propValue(t, depth-1)
		}
		return list
	default:
		object := map[string]any{}
		for range rapid.IntRange(0, 3).Draw(t, "fields") {
			object[rapid.StringMatching(`[a-z_]{1,8}`).Draw(t, "key")] = propValue(t, depth-1)
		}
		return object
	}
}

// propCompactionItem is a compaction item as the API might send one. It
// has encrypted content and an id or none. It also has fields the
// provider doesn't know.
func propCompactionItem(t *rapid.T) string {
	item := map[string]any{"type": "compaction", "encrypted_content": rapid.String().Draw(t, "encrypted content")}
	if rapid.Bool().Draw(t, "has an id") {
		item["id"] = "cmp_" + rapid.StringMatching(`[0-9a-f]{1,40}`).Draw(t, "id")
	}
	known := map[string]bool{"type": true, "id": true, "encrypted_content": true}
	for range rapid.IntRange(0, 3).Draw(t, "unknown fields") {
		key := rapid.StringMatching(`[a-z_]{1,12}`).Filter(func(k string) bool { return !known[k] }).Draw(t, "unknown key")
		item[key] = propValue(t, 2)
	}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}

// propSameJSON fails unless got holds the same JSON value as want.
func propSameJSON(t *rapid.T, want, got string) {
	var w, g any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want isn't JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("got isn't JSON (%s): %v", got, err)
	}
	if !reflect.DeepEqual(w, g) {
		t.Fatalf("sent %s, want %s", got, want)
	}
}

// Any compaction item survives the whole trip a caller puts it through.
// The item is kept as reasoning content and made a part of the next
// prompt. The prompt is stored as JSON, the way a caller stores a session.
// Then the item is sent back. What goes out is what came in.
func TestProperty_CompactionItemSurvivesTheRoundTrip(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		item := propCompactionItem(t)
		content := compactionContent(item)
		message := fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ReasoningPart{Text: content.Text, ProviderOptions: fantasy.ProviderOptions(content.ProviderMetadata)},
		}}
		data, err := json.Marshal(message)
		if err != nil {
			t.Fatalf("store: %v", err)
		}
		var stored fantasy.Message
		if err := json.Unmarshal(data, &stored); err != nil {
			t.Fatalf("load: %v", err)
		}

		input, _ := toResponsesPrompt(fantasy.Prompt{fantasy.NewUserMessage("Hello"), stored}, "system", rapid.Bool().Draw(t, "store"))
		if len(input) != 2 {
			t.Fatalf("%d input items, want the user's and the item", len(input))
		}
		sent, err := json.Marshal(input[1])
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		propSameJSON(t, item, string(sent))
	})
}

// Replay sends each part of any assistant turn as the kind of item it
// is, in order. Compaction items go as themselves and text as messages.
// Tool calls go as function calls. Provider-executed calls go as item
// references when stored, and not at all otherwise. Other reasoning is
// never sent. Turns with nothing to send are dropped, with a warning.
func TestProperty_ReplayKeepsEachPartInOrder(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		store := rapid.Bool().Draw(t, "store")
		var parts []fantasy.MessagePart
		var want, items []string
		// marker is in every reasoning part that isn't a compaction. The marker
		// is that part's text and its encrypted content. Finding the marker in
		// any item sent means one of those parts was replayed.
		marker := "never-sent-reasoning"
		for i := range rapid.IntRange(0, 6).Draw(t, "parts") {
			switch rapid.SampledFrom([]string{"compaction", "text", "reasoning", "bare reasoning", "tool call", "provider call"}).Draw(t, "part") {
			case "compaction":
				item := propCompactionItem(t)
				parts = append(parts, fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{Name: &ResponsesCompactionMetadata{Item: json.RawMessage(item)}}})
				want = append(want, "compaction")
				items = append(items, item)
			case "text":
				parts = append(parts, fantasy.TextPart{Text: rapid.StringN(1, 20, -1).Draw(t, "text")})
				want = append(want, "message")
			case "reasoning":
				encrypted := marker
				parts = append(parts, fantasy.ReasoningPart{Text: marker, ProviderOptions: fantasy.ProviderOptions{
					Name: &ResponsesReasoningMetadata{ItemID: "rs_x", EncryptedContent: &encrypted},
				}})
			case "bare reasoning":
				parts = append(parts, fantasy.ReasoningPart{Text: marker})
			case "tool call":
				parts = append(parts, fantasy.ToolCallPart{ToolCallID: "call_" + string(rune('a'+i)), ToolName: "lookup", Input: "{}"})
				want = append(want, "function_call")
			case "provider call":
				parts = append(parts, fantasy.ToolCallPart{ToolCallID: "ws_" + string(rune('a'+i)), ToolName: "web_search", ProviderExecuted: true})
				if store {
					want = append(want, "item_reference")
				}
			}
		}
		prompt := fantasy.Prompt{fantasy.NewUserMessage("Hello"), {Role: fantasy.MessageRoleAssistant, Content: parts}}
		input, warnings := toResponsesPrompt(prompt, "system", store)

		dropped := false
		for _, w := range warnings {
			if strings.Contains(w.Message, "dropping empty assistant message") {
				dropped = true
			}
		}
		if len(want) == 0 {
			if len(input) != 1 || !dropped {
				t.Fatalf("a turn with nothing to send: %d items, dropped %v; want 1 item, dropped", len(input), dropped)
			}
			return
		}
		if dropped {
			t.Fatalf("a turn with %v was dropped", want)
		}
		var got []string
		compactions := 0
		for _, item := range input[1:] {
			data, err := json.Marshal(item)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if strings.Contains(string(data), marker) {
				t.Fatalf("reasoning other than compaction was sent: %s", data)
			}
			switch {
			case item.OfCompaction != nil:
				got = append(got, "compaction")
				propSameJSON(t, items[compactions], string(data))
				compactions++
			case item.OfMessage != nil:
				got = append(got, "message")
			case item.OfFunctionCall != nil:
				got = append(got, "function_call")
			case item.OfItemReference != nil:
				got = append(got, "item_reference")
			default:
				got = append(got, "other")
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("sent %v, want %v", got, want)
		}
	})
}

// These rules hold for any output limit and tool choice. They hold with
// compacting on demand or without it, and with tools or without them. The
// trigger goes last exactly when compacting. The limit is sent unless
// compacting and under 20,000. The limit's warning comes exactly when the
// limit is left out. With tools given, a tool choice is dropped exactly
// when compacting and it's required or names a tool. The tool choice's
// warning comes exactly then. Without tools no tool choice is sent, and
// nothing is warned about it.
func TestProperty_OnDemandRules(t *testing.T) {
	t.Parallel()

	lookup := fantasy.FunctionTool{Name: "lookup", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}
	rapid.Check(t, func(t *rapid.T) {
		compact := rapid.Bool().Draw(t, "compact")
		var maxOut *int64
		if rapid.Bool().Draw(t, "has a limit") {
			v := rapid.OneOf(rapid.Int64Range(1, 40000), rapid.Just[int64](compactionTriggerMinOutput-1), rapid.Just[int64](compactionTriggerMinOutput)).Draw(t, "limit")
			maxOut = &v
		}
		choiceName := rapid.SampledFrom([]string{"unset", "auto", "none", "required", "named"}).Draw(t, "tool choice")
		var choice *fantasy.ToolChoice
		switch choiceName {
		case "auto":
			c := fantasy.ToolChoiceAuto
			choice = &c
		case "none":
			c := fantasy.ToolChoiceNone
			choice = &c
		case "required":
			c := fantasy.ToolChoiceRequired
			choice = &c
		case "named":
			c := fantasy.ToolChoice("lookup")
			choice = &c
		}
		call := testCall(fantasy.Prompt{fantasy.NewUserMessage("Hello")}, &ResponsesProviderOptions{Compact: &compact})
		call.MaxOutputTokens = maxOut
		withTools := rapid.Bool().Draw(t, "with tools")
		if withTools {
			call.Tools = []fantasy.Tool{lookup}
		}
		call.ToolChoice = choice

		params, warnings, err := testResponsesLM().prepareParams(call)
		if err != nil {
			t.Fatalf("prepareParams: %v", err)
		}
		warned := map[string]bool{}
		for _, w := range warnings {
			warned[w.Setting] = true
		}

		input := params.Input.OfInputItemList
		last := len(input) > 0 && input[len(input)-1].OfCompactionTrigger != nil
		if last != compact {
			t.Fatalf("compact %v, trigger last %v", compact, last)
		}

		leftOut := compact && maxOut != nil && *maxOut < compactionTriggerMinOutput
		sent := maxOut != nil && !leftOut
		if params.MaxOutputTokens.Valid() != sent {
			t.Fatalf("limit %v, compact %v: sent %v, want %v", maxOut, compact, params.MaxOutputTokens.Valid(), sent)
		}
		if sent && params.MaxOutputTokens.Value != *maxOut {
			t.Fatalf("limit sent as %d, want %d", params.MaxOutputTokens.Value, *maxOut)
		}
		if warned["MaxOutputTokens"] != leftOut {
			t.Fatalf("limit %v, compact %v: warned %v, want %v", maxOut, compact, warned["MaxOutputTokens"], leftOut)
		}

		dropped := withTools && compact && (choiceName == "required" || choiceName == "named")
		hasChoice := params.ToolChoice.OfToolChoiceMode.Valid() || params.ToolChoice.OfFunctionTool != nil
		if hasChoice != (withTools && choice != nil && !dropped) {
			t.Fatalf("tool choice %s, tools %v, compact %v: sent %v", choiceName, withTools, compact, hasChoice)
		}
		if warned["ToolChoice"] != dropped {
			t.Fatalf("tool choice %s, tools %v, compact %v: warned %v, want %v", choiceName, withTools, compact, warned["ToolChoice"], dropped)
		}
		wantTools := 0
		if withTools {
			wantTools = 1
		}
		if len(params.Tools) != wantTools {
			t.Fatalf("%d tools sent, want %d whatever the choice", len(params.Tools), wantTools)
		}
	})
}

// Any compaction options survive being handed over as a map decoded from
// JSON. That is how options kept in a JSON config arrive.
func TestProperty_OptionsSurviveAMap(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		var options ResponsesProviderOptions
		for range rapid.IntRange(0, 3).Draw(t, "entries") {
			entry := ResponsesContextManagement{Type: ResponsesContextManagementCompaction}
			if rapid.Bool().Draw(t, "has a threshold") {
				// Numbers from a map decode as float64, exact up to 2^53.
				v := rapid.Int64Range(1, 1<<53).Draw(t, "threshold")
				entry.CompactThreshold = &v
			}
			options.ContextManagement = append(options.ContextManagement, entry)
		}
		if rapid.Bool().Draw(t, "sets compact") {
			v := rapid.Bool().Draw(t, "compact")
			options.Compact = &v
		}
		type plain ResponsesProviderOptions
		data, err := json.Marshal(plain(options))
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var config map[string]any
		if err := json.Unmarshal(data, &config); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		parsed, err := ParseResponsesOptions(config)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if !reflect.DeepEqual(parsed.ContextManagement, options.ContextManagement) {
			t.Fatalf("context management came back as %+v, want %+v", parsed.ContextManagement, options.ContextManagement)
		}
		if !reflect.DeepEqual(parsed.Compact, options.Compact) {
			t.Fatalf("compact came back as %v, want %v", parsed.Compact, options.Compact)
		}
	})
}

// Any context management goes out in the request as set. There is one
// entry for each, in order. Each entry has its type and its threshold or
// none.
func TestProperty_ContextManagementGoesOutAsSet(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		var entries []ResponsesContextManagement
		var want []any
		for range rapid.IntRange(0, 3).Draw(t, "entries") {
			entry := ResponsesContextManagement{Type: ResponsesContextManagementCompaction}
			wire := map[string]any{"type": "compaction"}
			if rapid.Bool().Draw(t, "has a threshold") {
				v := rapid.Int64Range(1, 1<<53).Draw(t, "threshold")
				entry.CompactThreshold = &v
				wire["compact_threshold"] = float64(v)
			}
			entries = append(entries, entry)
			want = append(want, wire)
		}
		params, _, err := testResponsesLM().prepareParams(testCall(fantasy.Prompt{fantasy.NewUserMessage("Hello")}, &ResponsesProviderOptions{ContextManagement: entries}))
		if err != nil {
			t.Fatalf("prepareParams: %v", err)
		}
		data, err := json.Marshal(params)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(data, &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		got, sent := body["context_management"]
		if len(want) == 0 {
			if sent {
				t.Fatalf("no entries, but sent %v", got)
			}
			return
		}
		if !reflect.DeepEqual(got, any(want)) {
			t.Fatalf("sent %v, want %v", got, want)
		}
	})
}
