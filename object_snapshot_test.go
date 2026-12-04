package fantasy

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// Each Object part is a full parsed snapshot, not a JSON merge patch.
func TestStreamObjectResultObjectKeepsOneSnapshot(t *testing.T) {
	t.Parallel()

	t.Run("drop disappeared keys", func(t *testing.T) {
		t.Parallel()

		parts := []ObjectStreamPart{
			{Type: ObjectStreamPartTypeObject, Object: map[string]any{"draft": "provisional", "name": "before"}},
			{Type: ObjectStreamPartTypeObject, Object: map[string]any{"name": "after"}},
			{Type: ObjectStreamPartTypeFinish, FinishReason: FinishReasonStop},
		}
		stream := NewStreamObjectResult[map[string]string](t.Context(), func(yield func(ObjectStreamPart) bool) {
			for _, part := range parts {
				if !yield(part) {
					return
				}
			}
		})
		result, err := stream.Object()
		require.NoError(t, err)
		require.Equal(t, map[string]string{"name": "after"}, result.Object)
		require.JSONEq(t, `{"name":"after"}`, result.RawText)
		require.Equal(t, FinishReasonStop, result.FinishReason)
	})

	t.Run("ignore a partially decoded invalid snapshot", func(t *testing.T) {
		t.Parallel()

		type record struct {
			A string `json:"a"`
			Z int    `json:"z"`
		}
		stream := NewStreamObjectResult[record](t.Context(), func(yield func(ObjectStreamPart) bool) {
			if !yield(ObjectStreamPart{
				Type: ObjectStreamPartTypeObject, Object: json.RawMessage(`{"a":"kept","z":7}`),
			}) {
				return
			}
			yield(ObjectStreamPart{
				Type: ObjectStreamPartTypeObject, Object: json.RawMessage(`{"a":"overwritten","z":"not an integer"}`),
			})
		})
		result, err := stream.Object()
		require.NoError(t, err)
		require.Equal(t, record{A: "kept", Z: 7}, result.Object)
		require.JSONEq(t, `{"a":"kept","z":7}`, result.RawText)
	})
}
