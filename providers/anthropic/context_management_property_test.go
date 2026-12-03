package anthropic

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

// propUnknownFields adds fields the provider doesn't know to block.
func propUnknownFields(t *rapid.T, block map[string]any, known ...string) {
	isKnown := map[string]bool{}
	for _, k := range known {
		isKnown[k] = true
	}
	for range rapid.IntRange(0, 3).Draw(t, "unknown fields") {
		key := rapid.StringMatching(`[a-z_]{1,12}`).Filter(func(k string) bool { return !isKnown[k] }).Draw(t, "unknown key")
		block[key] = propValue(t, 2)
	}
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

// Any compaction block survives the whole trip a caller puts it through.
// The block is kept as reasoning content and made a part of the next
// prompt. The prompt is stored as JSON, the way a caller stores a session.
// Then the block is sent back. What goes out is what came in, with
// sending reasoning on or off.
func TestProperty_CompactionBlockSurvivesTheRoundTrip(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		block := map[string]any{"type": "compaction", "content": rapid.String().Draw(t, "summary")}
		if rapid.Bool().Draw(t, "has encrypted content") {
			block["encrypted_content"] = rapid.String().Draw(t, "encrypted content")
		}
		if rapid.Bool().Draw(t, "is signed") {
			block["signature"] = rapid.StringMatching(`[A-Za-z0-9+/=_-]{1,40}`).Draw(t, "signature")
		}
		propUnknownFields(t, block, "type", "content", "encrypted_content", "signature", "cache_control")
		raw, err := json.Marshal(block)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}

		content := compactionContent(string(raw), rapid.SampledFrom([]string{"", compactBeta, onDemandCompactBeta}).Draw(t, "beta"))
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

		prompt := fantasy.Prompt{fantasy.NewUserMessage("Hello"), stored, fantasy.NewUserMessage("And then?")}
		_, messages, _ := toPrompt(prompt, rapid.Bool().Draw(t, "send reasoning"))
		if len(messages) != 3 {
			t.Fatalf("%d messages, want 3", len(messages))
		}
		sent, err := json.Marshal(messages[1])
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var assistant struct {
			Content []json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(sent, &assistant); err != nil || len(assistant.Content) != 1 {
			t.Fatalf("the assistant turn went out as %s", sent)
		}
		propSameJSON(t, string(raw), string(assistant.Content[0]))
	})
}

// However a stream splits a compaction block into deltas, the block it
// builds holds the summary and the encrypted content whole and in order.
// The start block's other fields are kept. The text handed on is the
// summary the deltas carried.
func TestProperty_StreamedBlockAssemblesWhole(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		start := map[string]any{"type": "compaction", "content": nil}
		var summary, encrypted strings.Builder
		hasSummary, hasEncrypted := false, false
		if rapid.Bool().Draw(t, "start has a summary") {
			s := rapid.String().Draw(t, "start summary")
			start["content"] = s
			summary.WriteString(s)
			hasSummary = true
		}
		if rapid.Bool().Draw(t, "start has encrypted content") {
			e := rapid.String().Draw(t, "start encrypted content")
			start["encrypted_content"] = e
			encrypted.WriteString(e)
			hasEncrypted = true
		}
		propUnknownFields(t, start, "type", "content", "encrypted_content")
		startEvent, err := json.Marshal(map[string]any{"type": "content_block_start", "index": 0, "content_block": start})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		open := newOpenCompaction(string(startEvent))

		var handedOn, carried strings.Builder
		for range rapid.IntRange(0, 6).Draw(t, "deltas") {
			delta := map[string]any{"type": "compaction_delta"}
			if rapid.Bool().Draw(t, "carries summary") {
				s := rapid.String().Draw(t, "summary chunk")
				delta["content"] = s
				summary.WriteString(s)
				carried.WriteString(s)
				hasSummary = true
			}
			if rapid.Bool().Draw(t, "carries encrypted content") {
				e := rapid.String().Draw(t, "encrypted chunk")
				delta["encrypted_content"] = e
				encrypted.WriteString(e)
				hasEncrypted = true
			}
			event, err := json.Marshal(map[string]any{"type": "content_block_delta", "index": 0, "delta": delta})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			handedOn.WriteString(open.delta(string(event)))
		}

		var got map[string]any
		if err := json.Unmarshal(open.block(), &got); err != nil {
			t.Fatalf("the block isn't JSON: %v", err)
		}
		want := map[string]any{}
		for k, v := range start {
			want[k] = v
		}
		if hasSummary {
			want["content"] = summary.String()
		}
		if hasEncrypted {
			want["encrypted_content"] = encrypted.String()
		}
		roundTrip, _ := json.Marshal(want)
		var wantJSON map[string]any
		_ = json.Unmarshal(roundTrip, &wantJSON)
		if !reflect.DeepEqual(got, wantJSON) {
			t.Fatalf("built %v, want %v", got, wantJSON)
		}
		if handedOn.String() != carried.String() {
			t.Fatalf("handed on %q, the deltas carried %q", handedOn.String(), carried.String())
		}
	})
}

// Any context management survives being handed over as a map decoded
// from JSON. That is how options kept in a JSON config arrive. Only the forms
// the provider supports are drawn. Those are clear_tool_inputs as a bool
// and keep as an amount.
func TestProperty_ContextManagementSurvivesAMap(t *testing.T) {
	t.Parallel()

	amount := func(t *rapid.T, label string, kinds ...ContextAmountType) *ContextAmount {
		if !rapid.Bool().Draw(t, "has "+label) {
			return nil
		}
		// Numbers from a map decode as float64, exact up to 2^53.
		return &ContextAmount{
			Type:  rapid.SampledFrom(kinds).Draw(t, label+" type"),
			Value: rapid.Int64Range(0, 1<<53).Draw(t, label+" value"),
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		var edits []ContextEdit
		for range rapid.IntRange(1, 3).Draw(t, "edits") {
			edit := ContextEdit{Type: rapid.SampledFrom([]ContextEditType{ContextEditClearToolUses, ContextEditClearThinking, ContextEditCompact}).Draw(t, "edit")}
			switch edit.Type {
			case ContextEditClearToolUses:
				edit.Trigger = amount(t, "trigger", ContextAmountInputTokens, ContextAmountToolUses)
				edit.Keep = amount(t, "keep", ContextAmountToolUses)
				edit.ClearAtLeast = amount(t, "clear at least", ContextAmountInputTokens)
				if rapid.Bool().Draw(t, "excludes tools") {
					edit.ExcludeTools = rapid.SliceOfN(rapid.StringMatching(`[a-z_]{1,10}`), 1, 3).Draw(t, "excluded")
				}
				if rapid.Bool().Draw(t, "sets clear tool inputs") {
					v := rapid.Bool().Draw(t, "clear tool inputs")
					edit.ClearToolInputs = &v
				}
			case ContextEditClearThinking:
				edit.Keep = amount(t, "keep", ContextAmountThinkingTurns, ContextAmountAll)
				if edit.Keep != nil && edit.Keep.Type == ContextAmountAll {
					// all has its own JSON, {"type":"all"}. It has no value.
					edit.Keep.Value = 0
				}
			case ContextEditCompact:
				edit.Trigger = amount(t, "trigger", ContextAmountInputTokens)
				if rapid.Bool().Draw(t, "has instructions") {
					v := rapid.String().Draw(t, "instructions")
					edit.Instructions = &v
				}
				if rapid.Bool().Draw(t, "sets pause") {
					v := rapid.Bool().Draw(t, "pause")
					edit.PauseAfterCompaction = &v
				}
			}
			edits = append(edits, edit)
		}
		data, err := json.Marshal(map[string]any{"context_management": ContextManagement{Edits: edits}})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var config map[string]any
		if err := json.Unmarshal(data, &config); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		parsed, err := ParseOptions(config)
		if err != nil {
			t.Fatalf("parse %s: %v", data, err)
		}
		if parsed.ContextManagement == nil || !reflect.DeepEqual(parsed.ContextManagement.Edits, edits) {
			t.Fatalf("came back as %+v, want %+v", parsed.ContextManagement, edits)
		}
	})
}
