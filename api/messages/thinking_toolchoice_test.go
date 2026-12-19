package messages

import (
	"errors"
	"testing"

	"charm.land/fantasy/v2"
)

// The API answers 400 to tool_choice any or tool with thinking on, so
// NewRequest refuses the combination instead of sending it.
func TestThinkingForcedToolRejected(t *testing.T) {
	tools := []fantasy.ToolSpec{{Name: "f", Schema: []byte(`{"type":"object"}`)}}
	cases := []struct {
		name    string
		mode    fantasy.ToolChoiceMode
		tool    string
		opts    *Options
		effort  fantasy.Effort
		wantErr bool
	}{
		{"required+budget", fantasy.ToolRequired, "", nil, fantasy.EffortHigh, true},
		{"named+budget", fantasy.ToolNamed, "f", nil, fantasy.EffortLow, true},
		{"required+adaptive", fantasy.ToolRequired, "", &Options{AdaptiveThinking: true}, fantasy.EffortHigh, true},
		{"auto+thinking", fantasy.ToolAuto, "", nil, fantasy.EffortHigh, false},
		{"none+thinking", fantasy.ToolNone, "", nil, fantasy.EffortHigh, false},
		{"required+thinking off", fantasy.ToolRequired, "", nil, fantasy.EffortNone, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &fantasy.Request{
				Model:      "claude-sonnet-4",
				Messages:   []fantasy.Message{fantasy.User("hi")},
				Tools:      tools,
				ToolChoice: fantasy.ToolChoice{Mode: c.mode, Name: c.tool},
				Reasoning:  &fantasy.ReasoningConfig{Effort: c.effort},
			}
			_, err := NewRequest(r, c.opts)
			if !c.wantErr {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var fe *fantasy.Error
			if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != "tool_choice" {
				t.Fatalf("err = %#v", err)
			}
			if fe.Message == "" {
				t.Fatal("empty message")
			}
		})
	}
}

// Without reasoning a forced tool is still sent.
func TestForcedToolWithoutThinking(t *testing.T) {
	r := &fantasy.Request{
		Model:      "claude-sonnet-4",
		Messages:   []fantasy.Message{fantasy.User("hi")},
		Tools:      []fantasy.ToolSpec{{Name: "f", Schema: []byte(`{"type":"object"}`)}},
		ToolChoice: fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "f"},
	}
	w, err := NewRequest(r, nil)
	if err != nil || w.ToolChoice == nil || w.ToolChoice.Type != "tool" {
		t.Fatalf("%v %+v", err, w)
	}
}
