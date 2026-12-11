package kronk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"testing"

	"charm.land/fantasy"
	"github.com/ardanlabs/kronk/sdk/kronk/model"
)

type fakeChatModel struct {
	chatResponse   model.ChatResponse
	chatErr        error
	streamResponse []model.ChatResponse
	streamErr      error
	document       model.D
	modelInfo      model.ModelInfo
}

func (f *fakeChatModel) Chat(_ context.Context, d model.D) (model.ChatResponse, error) {
	f.document = d
	return f.chatResponse, f.chatErr
}

func (f *fakeChatModel) ChatStreaming(_ context.Context, d model.D) (<-chan model.ChatResponse, error) {
	f.document = d
	if f.streamErr != nil {
		return nil, f.streamErr
	}

	ch := make(chan model.ChatResponse, len(f.streamResponse))
	for _, response := range f.streamResponse {
		ch <- response
	}
	close(ch)

	return ch, nil
}

func (f *fakeChatModel) ModelInfo() model.ModelInfo {
	return f.modelInfo
}

func TestPrepareDocumentToolChoice(t *testing.T) {
	lm := languageModel{
		provider:        Name,
		prepareCallFunc: DefaultPrepareCallFunc,
		toPromptFunc:    DefaultToPrompt,
	}
	tool := fantasy.FunctionTool{Name: "weather", InputSchema: map[string]any{"type": "object"}}

	tests := []struct {
		name       string
		toolChoice fantasy.ToolChoice
		want       any
	}{
		{name: "none", toolChoice: fantasy.ToolChoiceNone, want: "none"},
		{name: "auto", toolChoice: fantasy.ToolChoiceAuto, want: "auto"},
		{name: "required", toolChoice: fantasy.ToolChoiceRequired, want: "required"},
		{
			name:       "specific",
			toolChoice: fantasy.SpecificToolChoice("weather"),
			want: model.D{
				"type": "function",
				"function": model.D{
					"name": "weather",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, _, err := lm.prepareDocument(fantasy.Call{
				Tools:      []fantasy.Tool{tool},
				ToolChoice: &tt.toolChoice,
			})
			if err != nil {
				t.Fatalf("prepareDocument: %v", err)
			}
			if got := d["tool_choice"]; !reflect.DeepEqual(got, tt.want) {
				t.Errorf("tool_choice: got %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestGenerateResponse(t *testing.T) {
	finishReason := model.FinishReasonTool
	client := fakeChatModel{
		modelInfo: model.ModelInfo{
			ID:            "loaded-model",
			Desc:          "test model",
			Type:          "Dense",
			HasProjection: true,
			Size:          1024,
			VRAMTotal:     768,
			SlotMemory:    256,
		},
		chatResponse: model.ChatResponse{
			Model:             "response-model",
			SystemFingerprint: "fp_kronk",
			Choices: []model.Choice{
				{
					FinishReasonPtr: &finishReason,
					Message: &model.ResponseMessage{
						Content: "calling weather",
						ToolCalls: []model.ResponseToolCall{
							{
								ID: "call-1",
								Function: model.ResponseToolCallFunction{
									Name:      "weather",
									Arguments: model.ToolCallArguments{"city": "Paris"},
								},
							},
						},
					},
				},
			},
			Usage: &model.Usage{
				PromptTokens:        12,
				PromptTokensDetails: model.PromptTokensDetails{CachedTokens: 3},
				CompletionTokens:    4,
				TotalTokens:         16,
				TokensPerSecond:     24.5,
				TimeToFirstTokenMS:  32.5,
				DraftTokens:         8,
				DraftAcceptedTokens: 6,
				DraftAcceptanceRate: 0.75,
				DraftCoverage:       0.5,
				DraftDisableReason:  "imc-hit",
			},
		},
	}
	lm := newLanguageModel("model", Name, &client)

	response, err := lm.Generate(t.Context(), fantasy.Call{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if got, want := response.Content.Text(), "calling weather"; got != want {
		t.Errorf("Content.Text: got %q, want %q", got, want)
	}
	toolCalls := response.Content.ToolCalls()
	if len(toolCalls) != 1 {
		t.Fatalf("Content.ToolCalls: got %d, want 1", len(toolCalls))
	}
	if got, want := toolCalls[0].Input, `{"city":"Paris"}`; got != want {
		t.Errorf("ToolCall.Input: got %q, want %q", got, want)
	}
	if got, want := response.Usage.TotalTokens, int64(16); got != want {
		t.Errorf("Usage.TotalTokens: got %d, want %d", got, want)
	}
	if got, want := response.Usage.InputTokens, int64(9); got != want {
		t.Errorf("Usage.InputTokens: got %d, want %d", got, want)
	}
	if got, want := response.Usage.CacheReadTokens, int64(3); got != want {
		t.Errorf("Usage.CacheReadTokens: got %d, want %d", got, want)
	}
	if got, want := response.FinishReason, fantasy.FinishReasonToolCalls; got != want {
		t.Errorf("FinishReason: got %q, want %q", got, want)
	}
	metadata, ok := response.ProviderMetadata[Name].(*ProviderMetadata)
	if !ok {
		t.Fatalf("ProviderMetadata: got %T, want *ProviderMetadata", response.ProviderMetadata[Name])
	}
	if got, want := metadata.Model, "response-model"; got != want {
		t.Errorf("ProviderMetadata.Model: got %q, want %q", got, want)
	}
	if got, want := metadata.SystemFingerprint, "fp_kronk"; got != want {
		t.Errorf("ProviderMetadata.SystemFingerprint: got %q, want %q", got, want)
	}
	if !metadata.HasProjection {
		t.Error("ProviderMetadata.HasProjection: got false, want true")
	}
	if got, want := metadata.TimeToFirstTokenMS, 32.5; got != want {
		t.Errorf("ProviderMetadata.TimeToFirstTokenMS: got %v, want %v", got, want)
	}
	if got, want := metadata.DraftAcceptedTokens, int64(6); got != want {
		t.Errorf("ProviderMetadata.DraftAcceptedTokens: got %d, want %d", got, want)
	}
}

func TestStreamResponse(t *testing.T) {
	toolFinish := model.FinishReasonTool
	client := fakeChatModel{
		modelInfo: model.ModelInfo{ID: "loaded-model", Type: "Dense"},
		streamResponse: []model.ChatResponse{
			{Model: "response-model", SystemFingerprint: "fp_kronk", Choices: []model.Choice{{Delta: &model.ResponseMessage{Reasoning: "thinking"}}}},
			{Choices: []model.Choice{{Delta: &model.ResponseMessage{ToolCallDeltas: []model.ResponseToolCallDelta{
				{ID: "call-1", Index: 0, Function: model.ResponseToolCallDeltaFunction{Name: "weather"}},
			}}}}},
			{Choices: []model.Choice{{Delta: &model.ResponseMessage{ToolCallDeltas: []model.ResponseToolCallDelta{
				{Index: 0, Function: model.ResponseToolCallDeltaFunction{Arguments: `{"city":"Paris"}`}},
			}}}}},
			{Choices: []model.Choice{{Delta: &model.ResponseMessage{}, FinishReasonPtr: &toolFinish}}},
			{Choices: []model.Choice{}, Usage: &model.Usage{
				PromptTokens:        12,
				PromptTokensDetails: model.PromptTokensDetails{CachedTokens: 3},
				CompletionTokens:    4,
				TotalTokens:         16,
				TokensPerSecond:     20,
				TimeToFirstTokenMS:  30,
				DraftTokens:         6,
				DraftAcceptedTokens: 5,
			}},
		},
	}
	lm := newLanguageModel("model", Name, &client)

	stream, err := lm.Stream(t.Context(), fantasy.Call{})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	var parts []fantasy.StreamPart
	for part := range stream {
		parts = append(parts, part)
	}

	wantTypes := []fantasy.StreamPartType{
		fantasy.StreamPartTypeReasoningStart,
		fantasy.StreamPartTypeReasoningDelta,
		fantasy.StreamPartTypeReasoningEnd,
		fantasy.StreamPartTypeToolInputStart,
		fantasy.StreamPartTypeToolInputDelta,
		fantasy.StreamPartTypeToolInputEnd,
		fantasy.StreamPartTypeToolCall,
		fantasy.StreamPartTypeFinish,
	}
	gotTypes := make([]fantasy.StreamPartType, len(parts))
	for i := range parts {
		gotTypes[i] = parts[i].Type
	}
	if !reflect.DeepEqual(gotTypes, wantTypes) {
		t.Fatalf("part types: got %v, want %v", gotTypes, wantTypes)
	}
	if got, want := parts[6].ToolCallInput, `{"city":"Paris"}`; got != want {
		t.Errorf("ToolCallInput: got %q, want %q", got, want)
	}
	if got, want := parts[7].Usage.TotalTokens, int64(16); got != want {
		t.Errorf("Usage.TotalTokens: got %d, want %d", got, want)
	}
	if got, want := parts[7].Usage.InputTokens, int64(9); got != want {
		t.Errorf("Usage.InputTokens: got %d, want %d", got, want)
	}
	if got, want := parts[7].Usage.CacheReadTokens, int64(3); got != want {
		t.Errorf("Usage.CacheReadTokens: got %d, want %d", got, want)
	}
	if got, want := parts[7].FinishReason, fantasy.FinishReasonToolCalls; got != want {
		t.Errorf("FinishReason: got %q, want %q", got, want)
	}
	metadata, ok := parts[7].ProviderMetadata[Name].(*ProviderMetadata)
	if !ok {
		t.Fatalf("ProviderMetadata: got %T, want *ProviderMetadata", parts[7].ProviderMetadata[Name])
	}
	if got, want := metadata.Model, "response-model"; got != want {
		t.Errorf("ProviderMetadata.Model: got %q, want %q", got, want)
	}
	if got, want := metadata.SystemFingerprint, "fp_kronk"; got != want {
		t.Errorf("ProviderMetadata.SystemFingerprint: got %q, want %q", got, want)
	}
	if got, want := metadata.TimeToFirstTokenMS, float64(30); got != want {
		t.Errorf("ProviderMetadata.TimeToFirstTokenMS: got %v, want %v", got, want)
	}
	if got, want := metadata.DraftAcceptedTokens, int64(5); got != want {
		t.Errorf("ProviderMetadata.DraftAcceptedTokens: got %d, want %d", got, want)
	}
	if got := client.document["stream_options"]; !reflect.DeepEqual(got, model.D{"include_usage": true}) {
		t.Errorf("stream_options: got %#v, want include_usage", got)
	}
}

func TestStreamIncomplete(t *testing.T) {
	tests := []struct {
		name    string
		ctx     context.Context
		wantErr error
	}{
		{name: "incomplete", ctx: t.Context(), wantErr: io.ErrUnexpectedEOF},
		{name: "canceled", ctx: canceledContext(), wantErr: context.Canceled},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lm := newLanguageModel("model", Name, &fakeChatModel{})
			stream, err := lm.Stream(tt.ctx, fantasy.Call{})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}

			var parts []fantasy.StreamPart
			for part := range stream {
				parts = append(parts, part)
			}
			if len(parts) != 1 || parts[0].Type != fantasy.StreamPartTypeError {
				t.Fatalf("parts: got %#v, want one error", parts)
			}
			if !errors.Is(parts[0].Error, tt.wantErr) {
				t.Errorf("Error: got %v, want %v", parts[0].Error, tt.wantErr)
			}
		})
	}
}

func TestStreamTerminalWithoutDelta(t *testing.T) {
	finishReason := model.FinishReasonLength
	client := fakeChatModel{
		streamResponse: []model.ChatResponse{
			{Choices: []model.Choice{{FinishReasonPtr: &finishReason}}},
		},
	}
	lm := newLanguageModel("model", Name, &client)

	stream, err := lm.Stream(t.Context(), fantasy.Call{})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	var parts []fantasy.StreamPart
	for part := range stream {
		parts = append(parts, part)
	}
	if len(parts) != 1 || parts[0].Type != fantasy.StreamPartTypeFinish {
		t.Fatalf("parts: got %#v, want one finish", parts)
	}
	if got, want := parts[0].FinishReason, fantasy.FinishReasonLength; got != want {
		t.Errorf("FinishReason: got %q, want %q", got, want)
	}
}

func TestStreamToolCallCompletion(t *testing.T) {
	tests := []struct {
		name         string
		arguments    []string
		finishReason string
		terminalArgs bool
		mappedFinish fantasy.FinishReason
		wantInput    string
		wantFinish   fantasy.FinishReason
		wantError    bool
	}{
		{name: "arguments on terminal chunk", arguments: []string{`{"city":`, `"Paris"}`}, terminalArgs: true, finishReason: model.FinishReasonTool, wantInput: `{"city":"Paris"}`, wantFinish: fantasy.FinishReasonToolCalls},
		{name: "no arguments", finishReason: model.FinishReasonTool, wantInput: `{}`, wantFinish: fantasy.FinishReasonToolCalls},
		{name: "no arguments on terminal chunk", terminalArgs: true, finishReason: model.FinishReasonTool, wantInput: `{}`, wantFinish: fantasy.FinishReasonToolCalls},
		{name: "malformed arguments are forwarded", arguments: []string{`{"city":`}, finishReason: model.FinishReasonTool, wantInput: `{"city":`, wantFinish: fantasy.FinishReasonToolCalls},
		{name: "missing terminal", arguments: []string{`{"city":"Paris"}`}, wantError: true},
		{name: "length with complete arguments", arguments: []string{`{"city":"Paris"}`}, finishReason: model.FinishReasonLength, wantFinish: fantasy.FinishReasonLength},
		{name: "length with partial arguments", arguments: []string{`{"city":`}, finishReason: model.FinishReasonLength, wantFinish: fantasy.FinishReasonLength},
		{name: "length without arguments", finishReason: model.FinishReasonLength, wantFinish: fantasy.FinishReasonLength},
		{name: "error with complete arguments", arguments: []string{`{"city":"Paris"}`}, finishReason: model.FinishReasonError, wantError: true},
		{name: "content filter", arguments: []string{`{"city":"Paris"}`}, finishReason: "content_filter", mappedFinish: fantasy.FinishReasonContentFilter, wantFinish: fantasy.FinishReasonContentFilter},
		{name: "unknown finish", arguments: []string{`{"city":"Paris"}`}, finishReason: "unexpected", wantInput: `{"city":"Paris"}`, wantFinish: fantasy.FinishReasonUnknown},
		{name: "stop preserves finish reason", arguments: []string{`{"city":"Paris"}`}, finishReason: model.FinishReasonStop, wantInput: `{"city":"Paris"}`, wantFinish: fantasy.FinishReasonStop},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			responses := []model.ChatResponse{{Choices: []model.Choice{{Delta: &model.ResponseMessage{ToolCallDeltas: []model.ResponseToolCallDelta{
				{ID: "call-1", Index: 0, Function: model.ResponseToolCallDeltaFunction{Name: "weather"}},
			}}}}}}
			for _, args := range tt.arguments {
				responses = append(responses, model.ChatResponse{Choices: []model.Choice{{Delta: &model.ResponseMessage{ToolCallDeltas: []model.ResponseToolCallDelta{
					{Index: 0, Function: model.ResponseToolCallDeltaFunction{Arguments: args}},
				}}}}})
			}
			if tt.finishReason != "" {
				if tt.terminalArgs {
					responses[len(responses)-1].Choices[0].FinishReasonPtr = &tt.finishReason
					responses[len(responses)-1].Choices[0].Delta.Content = "ready"
					responses[len(responses)-1].Choices[0].Delta.Reasoning = "thinking"
				} else {
					responses = append(responses, model.ChatResponse{Choices: []model.Choice{{FinishReasonPtr: &tt.finishReason}}})
				}
			}
			lm := newLanguageModel("model", Name, &fakeChatModel{streamResponse: responses})
			if tt.mappedFinish != "" {
				WithLanguageModelMapFinishReasonFunc(func(string) fantasy.FinishReason {
					return tt.mappedFinish
				})(lm)
			}
			stream, err := lm.Stream(t.Context(), fantasy.Call{})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			var calls []fantasy.StreamPart
			var finish fantasy.FinishReason
			var streamErr error
			var starts, ends int
			var text, reasoning string
			for part := range stream {
				switch part.Type {
				case fantasy.StreamPartTypeTextDelta:
					text += part.Delta
				case fantasy.StreamPartTypeReasoningDelta:
					reasoning += part.Delta
				case fantasy.StreamPartTypeToolInputStart:
					starts++
				case fantasy.StreamPartTypeToolInputEnd:
					ends++
				case fantasy.StreamPartTypeToolCall:
					calls = append(calls, part)
				case fantasy.StreamPartTypeFinish:
					finish = part.FinishReason
				case fantasy.StreamPartTypeError:
					streamErr = part.Error
				}
			}
			if (streamErr != nil) != tt.wantError {
				t.Errorf("stream error: got %v, want error %v", streamErr, tt.wantError)
			}
			if finish != tt.wantFinish {
				t.Errorf("finish reason: got %q, want %q", finish, tt.wantFinish)
			}
			if tt.terminalArgs && (text != "ready" || reasoning != "thinking") {
				t.Errorf("terminal content: got text %q and reasoning %q, want ready and thinking", text, reasoning)
			}
			if tt.wantInput == "" {
				if len(calls) != 0 {
					t.Errorf("tool calls: got %v, want none", calls)
				}
			} else {
				if len(calls) != 1 {
					t.Fatalf("tool calls: got %d, want 1", len(calls))
				}
				if calls[0].ID != "call-1" || calls[0].ToolCallName != "weather" || calls[0].ToolCallInput != tt.wantInput {
					t.Errorf("tool call: got %+v, want call-1 weather %s", calls[0], tt.wantInput)
				}
			}
			if !tt.wantError && (starts != 1 || ends != 1) {
				t.Errorf("input lifecycle: got %d starts and %d ends, want 1 each", starts, ends)
			}
		})
	}
}

func TestStreamMultipleToolCalls(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		name := "ordered complete calls"
		secondArgs := `{"city":"Rome"}`
		if invalid {
			name = "malformed call does not discard sibling"
			secondArgs = `{"city":`
		}
		t.Run(name, func(t *testing.T) {
			finishReason := model.FinishReasonTool
			lm := newLanguageModel("model", Name, &fakeChatModel{streamResponse: []model.ChatResponse{
				{Choices: []model.Choice{{Delta: &model.ResponseMessage{ToolCallDeltas: []model.ResponseToolCallDelta{
					{ID: "call-2", Index: 1, Function: model.ResponseToolCallDeltaFunction{Name: "forecast", Arguments: secondArgs}},
					{ID: "call-1", Index: 0, Function: model.ResponseToolCallDeltaFunction{Name: "weather", Arguments: `{"city":"Paris"}`}},
				}}}}},
				{Choices: []model.Choice{{FinishReasonPtr: &finishReason}}},
			}})
			stream, err := lm.Stream(t.Context(), fantasy.Call{})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			var calls []fantasy.StreamPart
			var ends []string
			var streamErr error
			for part := range stream {
				switch part.Type {
				case fantasy.StreamPartTypeToolCall:
					calls = append(calls, part)
				case fantasy.StreamPartTypeToolInputEnd:
					ends = append(ends, part.ID)
				case fantasy.StreamPartTypeError:
					streamErr = part.Error
				}
			}
			if streamErr != nil {
				t.Fatalf("stream error: %v", streamErr)
			}
			if len(calls) != 2 {
				t.Fatalf("tool calls: got %d, want 2", len(calls))
			}
			if calls[0].ID != "call-1" || calls[0].ToolCallName != "weather" || calls[0].ToolCallInput != `{"city":"Paris"}` ||
				calls[1].ID != "call-2" || calls[1].ToolCallName != "forecast" || calls[1].ToolCallInput != secondArgs {
				t.Errorf("tool calls: got %v, want weather Paris then forecast %s", calls, secondArgs)
			}
			if !reflect.DeepEqual(ends, []string{"call-1", "call-2"}) {
				t.Errorf("input ends: got %v, want [call-1 call-2]", ends)
			}
		})
	}
}

func TestStreamAgentToolRepair(t *testing.T) {
	tests := []struct {
		name       string
		finish     string
		custom     bool
		wantRepair bool
		wantCity   string
	}{
		{name: "default JSON repair", finish: model.FinishReasonTool, wantCity: "Paris"},
		{name: "custom repair", finish: model.FinishReasonTool, custom: true, wantRepair: true, wantCity: "Lyon"},
		{name: "length does not repair or execute", finish: model.FinishReasonLength, custom: true},
		{name: "unknown does not repair or execute", finish: "unexpected", custom: true},
		{name: "stop does not execute", finish: model.FinishReasonStop, custom: true, wantRepair: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const malformed = `{"city":"Paris"`
			lm := newLanguageModel("model", Name, &fakeChatModel{streamResponse: []model.ChatResponse{
				{Choices: []model.Choice{{Delta: &model.ResponseMessage{ToolCallDeltas: []model.ResponseToolCallDelta{
					{ID: "call-1", Index: 0, Function: model.ResponseToolCallDeltaFunction{Name: "weather", Arguments: malformed}},
				}}}}},
				{Choices: []model.Choice{{FinishReasonPtr: &tt.finish}}},
			}})
			type input struct {
				City string `json:"city"`
			}
			var city string
			tool := fantasy.NewAgentTool("weather", "Get weather", func(_ context.Context, in input, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
				city = in.City
				return fantasy.NewTextResponse("Weather for " + in.City), nil
			})
			opts := []fantasy.AgentOption{fantasy.WithTools(tool), fantasy.WithStopConditions(fantasy.StepCountIs(1))}
			streamCall := fantasy.AgentStreamCall{Prompt: "Get the weather"}
			var repaired bool
			if tt.custom {
				streamCall.RepairToolCall = func(_ context.Context, options fantasy.ToolCallRepairOptions) (*fantasy.ToolCallContent, error) {
					repaired = true
					if options.OriginalToolCall.Input != malformed || options.ValidationError == nil {
						t.Errorf("repair options: got %+v, want original malformed input and validation error", options)
					}
					call := options.OriginalToolCall
					call.Input = `{"city":"Lyon"}`
					return &call, nil
				}
			}
			result, err := fantasy.NewAgent(lm, opts...).Stream(t.Context(), streamCall)
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			if repaired != tt.wantRepair {
				t.Errorf("custom repair: got %v, want %v", repaired, tt.wantRepair)
			}
			if city != tt.wantCity {
				t.Errorf("tool execution: got city %q, want %q", city, tt.wantCity)
			}
			if tt.wantCity == "" {
				return
			}
			if len(result.Steps) != 1 {
				t.Fatalf("steps: got %d, want 1", len(result.Steps))
			}
			calls := result.Steps[0].Content.ToolCalls()
			if len(calls) != 1 {
				t.Fatalf("tool calls: got %d, want 1", len(calls))
			}
			var repairedInput input
			if err := json.Unmarshal([]byte(calls[0].Input), &repairedInput); err != nil {
				t.Fatalf("repaired input: %v", err)
			}
			if calls[0].Invalid || repairedInput.City != tt.wantCity {
				t.Errorf("repaired call: got %+v, want valid %s input", calls[0], tt.wantCity)
			}
		})
	}
}

func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
