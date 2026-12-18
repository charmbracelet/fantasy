package kronk

import (
	"encoding/base64"
	"errors"
	"reflect"
	"testing"

	"charm.land/fantasy"
	"github.com/ardanlabs/kronk/sdk/kronk/model"
)

func TestPrepareDocumentSampling(t *testing.T) {
	lm := languageModel{
		provider:        Name,
		prepareCallFunc: DefaultPrepareCallFunc,
		toPromptFunc:    DefaultToPrompt,
	}
	call := fantasy.Call{
		TopK:             new(int64(20)),
		FrequencyPenalty: new(0.2),
		PresencePenalty:  new(0.1),
	}

	d, warnings, err := lm.prepareDocument(call)
	if err != nil {
		t.Fatalf("prepareDocument: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings: got %v, want none", warnings)
	}

	tests := []struct {
		name string
		key  string
		want any
	}{
		{name: "top-k", key: "top_k", want: int64(20)},
		{name: "frequency penalty", key: "frequency_penalty", want: 0.2},
		{name: "presence penalty", key: "presence_penalty", want: 0.1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := d[tt.key]; got != tt.want {
				t.Errorf("%s: got %v, want %v", tt.key, got, tt.want)
			}
		})
	}
}

func TestDefaultPrepareCallFuncSampling(t *testing.T) {
	providerOptions := ProviderOptions{
		AdaptivePDecay:  new(0.9),
		AdaptivePTarget: new(0.1),
		DryAllowedLen:   new(int64(3)),
		DryBase:         new(1.75),
		DryMultiplier:   new(1.1),
		DryPenaltyLast:  new(int64(64)),
		Grammar:         new("root ::= \"yes\" | \"no\""),
		Logprobs:        new(true),
		MinP:            new(0.05),
		NumPredict:      new(int64(512)),
		ReasoningEffort: new("high"),
		RepeatLastN:     new(int64(32)),
		RepeatPenalty:   new(1.15),
		Seed:            new(int64(42)),
		Stop:            []string{"STOP"},
		Thinking:        new(false),
		TopK:            new(int64(20)),
		TopLogprobs:     new(int64(5)),
		XtcMinKeep:      new(int64(2)),
		XtcProbability:  new(0.5),
		XtcThreshold:    new(0.1),
	}
	call := fantasy.Call{
		ProviderOptions: NewProviderOptions(&providerOptions),
	}
	d := model.D{}

	warnings, err := DefaultPrepareCallFunc(nil, d, call)
	if err != nil {
		t.Fatalf("DefaultPrepareCallFunc: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings: got %v, want none", warnings)
	}

	want := model.D{
		"adaptive_p_decay":   0.9,
		"adaptive_p_target":  0.1,
		"dry_allowed_length": int64(3),
		"dry_base":           1.75,
		"dry_multiplier":     1.1,
		"dry_penalty_last_n": int64(64),
		"enable_thinking":    false,
		"grammar":            "root ::= \"yes\" | \"no\"",
		"logprobs":           true,
		"max_tokens":         int64(512),
		"min_p":              0.05,
		"reasoning_effort":   "high",
		"repeat_last_n":      int64(32),
		"repeat_penalty":     1.15,
		"seed":               int64(42),
		"stop":               []string{"STOP"},
		"top_k":              int64(20),
		"top_logprobs":       int64(5),
		"xtc_min_keep":       int64(2),
		"xtc_probability":    0.5,
		"xtc_threshold":      0.1,
	}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("document: got %#v, want %#v", d, want)
	}
}

func TestDefaultMapFinishReasonFunc(t *testing.T) {
	tests := []struct {
		name         string
		finishReason string
		want         fantasy.FinishReason
	}{
		{name: "stop", finishReason: model.FinishReasonStop, want: fantasy.FinishReasonStop},
		{name: "length", finishReason: model.FinishReasonLength, want: fantasy.FinishReasonLength},
		{name: "tool", finishReason: model.FinishReasonTool, want: fantasy.FinishReasonToolCalls},
		{name: "error", finishReason: model.FinishReasonError, want: fantasy.FinishReasonError},
		{name: "unknown", finishReason: "", want: fantasy.FinishReasonUnknown},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DefaultMapFinishReasonFunc(tt.finishReason); got != tt.want {
				t.Errorf("DefaultMapFinishReasonFunc: got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDefaultToPromptToolResults(t *testing.T) {
	image := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n"))
	audio := base64.StdEncoding.EncodeToString([]byte("RIFF\x24\x00\x00\x00WAVE"))
	tests := []struct {
		name        string
		output      fantasy.ToolResultOutputContent
		want        any
		wantWarning bool
	}{
		{
			name:   "image and text",
			output: fantasy.ToolResultOutputContentMedia{Data: image, MediaType: "image/png", Text: "the screenshot"},
			want: []model.D{
				{"type": "image_url", "image_url": model.D{"url": "data:image/png;base64," + image}},
				{"type": "text", "text": "the screenshot"},
			},
		},
		{
			name:   "audio without text",
			output: fantasy.ToolResultOutputContentMedia{Data: audio, MediaType: "audio/wav"},
			want: []model.D{
				{"type": "input_audio", "input_audio": model.D{"data": "data:audio/wav;base64," + audio}},
				{"type": "text", "text": "The tool returned audio/wav content."},
			},
		},
		{
			name:        "unsupported image preserves text",
			output:      fantasy.ToolResultOutputContentMedia{Data: image, MediaType: "image/svg+xml", Text: "a diagram"},
			want:        "a diagram",
			wantWarning: true,
		},
		{
			name:        "unsupported media without text",
			output:      fantasy.ToolResultOutputContentMedia{Data: audio, MediaType: "video/mp4"},
			want:        "The tool returned video/mp4 content, which cannot be displayed.",
			wantWarning: true,
		},
		{
			name:        "invalid base64 preserves text",
			output:      fantasy.ToolResultOutputContentMedia{Data: "%%%", MediaType: "image/png", Text: "capture failed"},
			want:        "capture failed",
			wantWarning: true,
		},
		{
			name:        "empty media without text",
			output:      fantasy.ToolResultOutputContentMedia{MediaType: "audio/wav"},
			want:        "The tool returned audio/wav content, which cannot be displayed.",
			wantWarning: true,
		},
		{name: "text stays a string", output: fantasy.ToolResultOutputContentText{Text: "42"}, want: "42"},
		{name: "error stays a string", output: fantasy.ToolResultOutputContentError{Error: errors.New("tool failed")}, want: "tool failed"},
	}
	// Signature fixtures exercise each supported container without model inference.
	for _, media := range []struct {
		mediaType string
		data      string
		partType  string
		field     string
	}{
		{"image/jpeg", "\xff\xd8\xff\xe0", "image_url", "url"},
		{"image/gif", "GIF89a", "image_url", "url"},
		{"image/webp", "RIFF\x04\x00\x00\x00WEBP", "image_url", "url"},
		{"audio/mpeg", "ID3\x04", "input_audio", "data"},
		{"audio/mp3", "\xff\xfb\x90\x00", "input_audio", "data"},
		{"audio/ogg", "OggS", "input_audio", "data"},
		{"audio/flac", "fLaC", "input_audio", "data"},
	} {
		encoded := base64.StdEncoding.EncodeToString([]byte(media.data))
		tests = append(tests, struct {
			name        string
			output      fantasy.ToolResultOutputContent
			want        any
			wantWarning bool
		}{
			name:   media.mediaType,
			output: fantasy.ToolResultOutputContentMedia{Data: encoded, MediaType: media.mediaType, Text: "tool attachment"},
			want: []model.D{
				{"type": media.partType, media.partType: model.D{media.field: "data:" + media.mediaType + ";base64," + encoded}},
				{"type": "text", "text": "tool attachment"},
			},
		})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prompt := fantasy.Prompt{
				{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
					fantasy.ToolCallPart{ToolCallID: "call_media", ToolName: "capture", Input: "{}"},
					fantasy.ToolCallPart{ToolCallID: "call_text", ToolName: "status", Input: "{}"},
				}},
				{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
					fantasy.ToolResultPart{ToolCallID: "call_media", Output: tt.output},
					fantasy.ToolResultPart{ToolCallID: "call_text", Output: fantasy.ToolResultOutputContentText{Text: "ready"}},
				}},
			}
			messages, warnings := DefaultToPrompt(prompt, "", "")
			if (len(warnings) > 0) != tt.wantWarning {
				t.Errorf("warnings: got %v, want warning %t", warnings, tt.wantWarning)
			}
			if len(messages) != 3 {
				t.Fatalf("message count: got %d, want 3", len(messages))
			}
			want := []model.D{
				{"role": "tool", "tool_call_id": "call_media", "content": tt.want},
				{"role": "tool", "tool_call_id": "call_text", "content": "ready"},
			}
			if !reflect.DeepEqual(messages[1:], want) {
				t.Errorf("tool messages: got %#v, want %#v", messages[1:], want)
			}
		})
	}
}
