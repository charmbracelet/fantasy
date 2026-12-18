package object

import (
	"reflect"
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/schema"
	"github.com/stretchr/testify/require"
)

func TestStreamWithToolFinalSnapshotReplacesDraft(t *testing.T) {
	t.Parallel()

	type recipe struct {
		Name  string `json:"name"`
		Draft string `json:"draft,omitempty"`
	}
	model := &warningsStreamModel{parts: []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeToolInputDelta, ID: "call-1", Delta: `{"name":"before","draft":"provisional"}`},
		{Type: fantasy.StreamPartTypeToolCall, ID: "call-1", ToolCallInput: `{"name":"after"}`},
		{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
	}}
	stream, err := StreamWithTool(t.Context(), model, fantasy.ObjectCall{
		Prompt: fantasy.Prompt{fantasy.NewUserMessage("generate")},
		Schema: schema.Generate(reflect.TypeOf(recipe{})),
	})
	require.NoError(t, err)

	result, err := fantasy.NewStreamObjectResult[recipe](t.Context(), stream).Object()
	require.NoError(t, err)
	require.Equal(t, recipe{Name: "after"}, result.Object)
	require.JSONEq(t, `{"name":"after"}`, result.RawText)
}
