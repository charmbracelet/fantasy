package v1compat

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"

	v1 "charm.land/fantasy"
	v2 "charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

const convoBytes = 1_800_000

// convo is a v2 conversation of about convoBytes of JSON: per turn a user
// message, an assistant message with signed reasoning, text and a tool call,
// and the tool's result.
func convo(tb testing.TB) []v2.Message {
	words := strings.Repeat("lorem ipsum dolor sit amet ", 400)
	var msgs []v2.Message
	size := 0
	for i := 0; size < convoBytes; i++ {
		id := fmt.Sprintf("toolu_%04d", i)
		turn := []v2.Message{
			v2.User(words[:600]),
			{Role: v2.RoleAssistant, Parts: []v2.Part{
				{Kind: v2.PartReasoning, Reasoning: &v2.Reasoning{Text: words[:1500], Signature: []byte(strings.Repeat("sig", 130)), Producer: "messages:m"}},
				v2.TextPart(words[:1200]),
				v2.ToolCallPart(v2.ToolCall{ID: id, Name: "write", Input: json.RawMessage(`{"path":"a/b.go","content":"` + words[:800] + `"}`)}),
			}},
			{Role: v2.RoleTool, Parts: []v2.Part{v2.ToolResultPart(v2.ToolResult{CallID: id, Name: "write", Parts: []v2.Part{v2.TextPart(words[:3000])}})}},
		}
		for _, m := range turn {
			b, err := json.Marshal(m)
			if err != nil {
				tb.Fatal(err)
			}
			size += len(b)
		}
		msgs = append(msgs, turn...)
	}
	return msgs
}

// prompt is the v1 form of msgs as v1's agent holds it; typed drops the
// carriers, leaving only v1's own metadata.
func prompt(msgs []v2.Message, typed bool) v1.Prompt {
	var out v1.Prompt
	for _, m := range msgs {
		vm := v1.Message{Role: v1.MessageRoleUser}
		switch m.Role {
		case v2.RoleAssistant:
			vm.Role = v1.MessageRoleAssistant
			vm.Content = historyOf(m.Parts)
			if typed {
				for i, p := range vm.Content {
					if o := p.Options(); o != nil {
						o = maps.Clone(o)
						delete(o, carrierKey)
						vm.Content[i] = withOptions(p, o)
					}
				}
			}
		case v2.RoleTool:
			vm.Role = v1.MessageRoleTool
			for _, p := range m.Parts {
				vm.Content = append(vm.Content, v1.ToolResultPart{ToolCallID: p.ToolResult.CallID, Output: v1.ToolResultOutputContentText{Text: p.ToolResult.Parts[0].Text}})
			}
		default:
			vm.Content = []v1.MessagePart{v1.TextPart{Text: m.Text()}}
		}
		out = append(out, vm)
	}
	return out
}

func BenchmarkConvert(b *testing.B) {
	msgs := convo(b)
	raw, _ := json.Marshal(msgs)
	l := LanguageModel(&fantasytest.Fake{}, WithModel("m")).(*lm)
	b.Logf("conversation: %d messages, %.2f MB of v2 JSON", len(msgs), float64(len(raw))/1e6)
	for _, typed := range []bool{false, true} {
		kind := map[bool]string{false: "carrier", true: "typed"}[typed]
		call := v1.Call{Prompt: prompt(msgs, typed)}
		b.Run("v1-to-v2/"+kind, func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				if _, _, _, err := l.request(call); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("v2-to-v1/"+kind, func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				for _, m := range msgs {
					for i := range m.Parts {
						contentOut(&m.Parts[i], "id", "")
					}
				}
			}
		})
		b.Run("round-trip/"+kind, func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				req, _, _, err := l.request(call)
				if err != nil {
					b.Fatal(err)
				}
				for _, m := range req.Messages {
					for i := range m.Parts {
						contentOut(&m.Parts[i], "id", "")
					}
				}
			}
		})
	}
}
