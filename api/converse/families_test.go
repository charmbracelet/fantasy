package converse

import (
	"errors"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// toolResult.status and toolChoice.any are documented for some families
// only; the rest must not get them.
func TestToolStatusAndChoiceByFamily(t *testing.T) {
	for _, c := range []struct {
		model  string
		status bool // toolResult.status "error" sent
		any    bool // toolChoice.any sent
	}{
		{"anthropic.claude-3-5-sonnet-20241022-v2:0", true, true},
		{"us.anthropic.claude-haiku-4-5-20251001-v1:0", true, true},
		{"arn:aws:bedrock:us-east-1:1:inference-profile/us.anthropic.claude-sonnet-4-5", true, true},
		{"amazon.nova-pro-v1:0", true, true},
		{"us.amazon.nova-2-lite-v1:0", true, true},
		{"mistral.mistral-large-2407-v1:0", false, true},
		{"us.mistral.mistral-large-2411-v1:0", false, true},
		{"mistral.mistral-small-2402-v1:0", false, false},
		{"mistral.ministral-3-8b-instruct", false, false},
		{"deepseek.v3.2", false, false},
		{"meta.llama3-1-70b-instruct-v1:0", false, false},
		{"openai.gpt-oss-20b-1:0", false, false},
		{"cohere.command-r-plus-v1:0", false, false},
		{"m", false, false},
	} {
		t.Run(c.model, func(t *testing.T) {
			got := convert(t, &fantasy.Request{
				Model: c.model,
				Tools: []fantasy.ToolSpec{{Name: "f"}},
				Messages: []fantasy.Message{
					fantasy.User("hi"),
					{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "t1", Name: "f", Input: []byte(`{}`)})}},
					{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: "t1", Name: "f", IsError: true, Parts: []fantasy.Part{fantasy.TextPart("boom")}})}},
				},
				ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolRequired},
			})
			if has := strings.Contains(got, `"status":"error"`); has != c.status {
				t.Errorf("status sent = %v, want %v: %s", has, c.status, got)
			}
			if has := strings.Contains(got, `"toolChoice":{"any":{}}`); has != c.any {
				t.Errorf("any sent = %v, want %v: %s", has, c.any, got)
			}
		})
	}
}

// A named choice is documented for Claude and Nova only, but recorded runs
// show other families accept it, so it is sent everywhere.
func TestNamedToolChoiceAllFamilies(t *testing.T) {
	for _, model := range []string{"anthropic.claude-x", "amazon.nova-pro-v1:0", "deepseek.v3.2", "mistral.ministral-3-8b-instruct"} {
		got := convert(t, &fantasy.Request{Model: model, Messages: []fantasy.Message{fantasy.User("hi")},
			Tools: []fantasy.ToolSpec{{Name: "f"}}, ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "f"}})
		if !strings.Contains(got, `"toolChoice":{"tool":{"name":"f"}}`) {
			t.Errorf("%s: %s", model, got)
		}
	}
}

// Claude takes only auto or none with thinking on; forcing a tool is
// refused rather than sent to a 400.
func TestThinkingForcedToolRejected(t *testing.T) {
	for _, c := range []struct {
		name    string
		model   string
		mode    fantasy.ToolChoiceMode
		effort  fantasy.Effort
		wantErr bool
	}{
		{"claude required", "us.anthropic.claude-haiku-4-5", fantasy.ToolRequired, fantasy.EffortHigh, true},
		{"claude named", "anthropic.claude-sonnet-4", fantasy.ToolNamed, fantasy.EffortLow, true},
		{"claude id only", "claude-sonnet-4", fantasy.ToolRequired, fantasy.EffortLow, true},
		{"claude auto", "us.anthropic.claude-haiku-4-5", fantasy.ToolAuto, fantasy.EffortHigh, false},
		{"claude none", "us.anthropic.claude-haiku-4-5", fantasy.ToolNone, fantasy.EffortHigh, false},
		{"claude thinking off", "us.anthropic.claude-haiku-4-5", fantasy.ToolRequired, fantasy.EffortNone, false},
		{"nova required with reasoning", "us.amazon.nova-2-lite-v1:0", fantasy.ToolRequired, fantasy.EffortHigh, false},
		{"mistral large required", "mistral.mistral-large-2407-v1:0", fantasy.ToolRequired, fantasy.EffortHigh, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewRequest(&fantasy.Request{
				Model: c.model, Messages: []fantasy.Message{fantasy.User("hi")},
				Tools:      []fantasy.ToolSpec{{Name: "f"}},
				ToolChoice: fantasy.ToolChoice{Mode: c.mode, Name: "f"},
				Reasoning:  &fantasy.ReasoningConfig{Effort: c.effort},
			}, nil)
			if !c.wantErr {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var fe *fantasy.Error
			if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != "tool_choice" || !strings.Contains(fe.Message, "auto or none") {
				t.Fatalf("err = %#v", err)
			}
		})
	}
}
