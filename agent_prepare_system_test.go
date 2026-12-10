package fantasy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrepareStepSystemPreservesMessages(t *testing.T) {
	t.Parallel()
	user := NewUserMessage("keep the question")
	extra := NewUserMessage("keep the follow-up")
	base := NewSystemMessage("default instructions")
	override := NewSystemMessage("step instructions")
	for _, tc := range []struct {
		name, system string
		replacement  []Message
		change       *string
		want         []Message
	}{
		{name: "add", change: new("step instructions"), want: []Message{override, user, extra}},
		{name: "replace", system: "default instructions", change: new("step instructions"), want: []Message{override, user, extra}},
		{name: "clear", system: "default instructions", change: new(""), want: []Message{user, extra}},
		{name: "replace with custom messages", system: "default instructions", replacement: []Message{user, extra}, change: new("step instructions"), want: []Message{override, user, extra}},
		{name: "clear with custom messages", system: "default instructions", replacement: []Message{user, extra}, change: new(""), want: []Message{user, extra}},
		{name: "keep", system: "default instructions", want: []Message{base, user, extra}},
		{name: "restore default on custom messages", system: "default instructions", replacement: []Message{user, extra}, change: new("default instructions"), want: []Message{base, user, extra}},
		{name: "use default instead of custom system", system: "default instructions", replacement: []Message{override, user, extra}, change: new("default instructions"), want: []Message{base, user, extra}},
		{name: "clear custom system with empty default", replacement: []Message{override, user, extra}, change: new(""), want: []Message{user, extra}},
		{name: "keep custom system without override", system: "default instructions", replacement: []Message{override, user, extra}, want: []Message{override, user, extra}},
	} {
		for _, method := range []string{"generate", "stream"} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				t.Parallel()
				var sent, supplied Prompt
				model := &mockLanguageModel{
					generateFunc: func(_ context.Context, call Call) (*Response, error) {
						sent = call.Prompt
						return &Response{Content: ResponseContent{TextContent{Text: "ok"}}, FinishReason: FinishReasonStop}, nil
					},
					streamFunc: func(_ context.Context, call Call) (StreamResponse, error) {
						sent = call.Prompt
						return func(yield func(StreamPart) bool) {
							yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonStop})
						}, nil
					},
				}
				a := NewAgent(model, WithSystemPrompt(tc.system))
				call := AgentCall{
					Messages: []Message{user, extra},
					PrepareStep: func(ctx context.Context, args PrepareStepFunctionOptions) (context.Context, PrepareStepResult, error) {
						supplied = args.Messages
						if tc.replacement != nil {
							supplied = append(Prompt(nil), tc.replacement...)
							return ctx, PrepareStepResult{System: tc.change, Messages: supplied}, nil
						}
						return ctx, PrepareStepResult{System: tc.change}, nil
					},
				}
				var err error
				if method == "generate" {
					_, err = a.Generate(t.Context(), call)
				} else {
					_, err = a.Stream(t.Context(), AgentStreamCall{Messages: call.Messages, PrepareStep: call.PrepareStep})
				}
				require.NoError(t, err)
				require.Equal(t, Prompt(tc.want), sent)
				wantOriginal := Prompt{user, extra}
				if tc.replacement != nil {
					wantOriginal = Prompt(tc.replacement)
				} else if tc.system != "" {
					wantOriginal = append(Prompt{base}, wantOriginal...)
				}
				require.Equal(t, wantOriginal, supplied, "the override must not mutate the source prompt")
			})
		}
	}
}
