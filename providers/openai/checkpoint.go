package openai

import (
	"encoding/json"
	"errors"

	"charm.land/fantasy"
)

// CompactionCheckpoint is the opaque provider item a host can store beside
// its own checkpoint and replay later. It has no readable summary.
type CompactionCheckpoint struct {
	Item json.RawMessage `json:"item"`
}

// CheckpointFromReasoning extracts a complete OpenAI compaction item. For an
// agent stream, use OnReasoningEnd. Ordinary reasoning returns false. The
// returned bytes do not alias the response.
func CheckpointFromReasoning(content fantasy.ReasoningContent) (CompactionCheckpoint, bool) {
	metadata := GetCompactionMetadata(fantasy.ProviderOptions(content.ProviderMetadata))
	if metadata == nil {
		return CompactionCheckpoint{}, false
	}
	return CompactionCheckpoint{Item: append(json.RawMessage(nil), metadata.Item...)}, true
}

// ReasoningPart reconstructs an item for a subsequent Responses API prompt.
// The host owns the cut, checkpoint adoption, storage and undo.
func (c CompactionCheckpoint) ReasoningPart() (fantasy.ReasoningPart, error) {
	var item struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(c.Item, &item) != nil || item.Type != "compaction" {
		return fantasy.ReasoningPart{}, errors.New("invalid compaction checkpoint: item missing or malformed")
	}
	return fantasy.ReasoningPart{ProviderOptions: fantasy.ProviderOptions{
		Name: &ResponsesCompactionMetadata{Item: append(json.RawMessage(nil), c.Item...)},
	}}, nil
}
