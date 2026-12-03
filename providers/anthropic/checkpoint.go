package anthropic

import (
	"encoding/json"
	"errors"

	"charm.land/fantasy"
)

// CompactionCheckpoint is the provider-owned part of a host's checkpoint.
// Store it alongside the host's cut, tail, and undo information. The block is
// opaque: preserve every field, including the beta flag, when storing it.
type CompactionCheckpoint struct {
	Text  string          `json:"text"`
	Block json.RawMessage `json:"block"`
	Beta  string          `json:"beta"`
}

// CheckpointFromReasoning extracts a completed compaction block from a
// Generate result or an AgentStream OnReasoningEnd callback. Ordinary
// thinking returns false. For streams, wait for the end callback: deltas do
// not carry the completed block. The returned bytes are independent of the
// response. Check the request's finish status before adopting a checkpoint.
func CheckpointFromReasoning(content fantasy.ReasoningContent) (CompactionCheckpoint, bool) {
	metadata := GetCompactionMetadata(fantasy.ProviderOptions(content.ProviderMetadata))
	if metadata == nil {
		return CompactionCheckpoint{}, false
	}
	return CompactionCheckpoint{
		Text: content.Text, Block: append(json.RawMessage(nil), metadata.Block...), Beta: metadata.Beta,
	}, true
}

// ReasoningPart reconstructs the provider block for a subsequent prompt.
// Place it at the provider-required boundary and retain the appropriate
// context-management option. This does not choose a cut or adopt a preview.
func (c CompactionCheckpoint) ReasoningPart() (fantasy.ReasoningPart, error) {
	var block struct {
		Type string `json:"type"`
	}
	if c.Beta == "" || json.Unmarshal(c.Block, &block) != nil || block.Type != "compaction" {
		return fantasy.ReasoningPart{}, errors.New("invalid compaction checkpoint: block or beta missing")
	}
	return fantasy.ReasoningPart{
		Text: c.Text,
		ProviderOptions: fantasy.ProviderOptions{Name: &CompactionMetadata{
			Block: append(json.RawMessage(nil), c.Block...), Beta: c.Beta,
		}},
	}, nil
}

// ResumeThresholdCompaction restores the required threshold edit when a
// prompt contains a threshold block and the host's options no longer have
// that edit. It keeps existing edits, adds the provider's default threshold,
// and leaves the inputs unchanged. It does not restore the original trigger
// or other edit settings: persist those separately if they matter. It refuses
// an on-demand request over a threshold block, which the API does not allow.
func ResumeThresholdCompaction(options *ProviderOptions, prompt fantasy.Prompt) (*ProviderOptions, bool, error) {
	threshold := false
	for _, message := range prompt {
		for _, part := range message.Content {
			metadata := GetCompactionMetadata(part.Options())
			if metadata != nil && metadata.Beta == compactBeta {
				threshold = true
			}
		}
	}
	if !threshold {
		return options, false, nil
	}
	var resumed ProviderOptions
	if options != nil {
		resumed = *options
	}
	if resumed.Compaction != nil {
		return nil, false, errors.New("on-demand compaction is not supported after threshold compaction")
	}
	var management ContextManagement
	if resumed.ContextManagement != nil {
		for _, edit := range resumed.ContextManagement.Edits {
			if edit.Type == ContextEditCompact {
				return options, false, nil
			}
		}
		management.Edits = append(management.Edits, resumed.ContextManagement.Edits...)
	}
	management.Edits = append(management.Edits, ContextEdit{Type: ContextEditCompact})
	resumed.ContextManagement = &management
	return &resumed, true, nil
}
