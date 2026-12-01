// Package contextmanagement offers host-neutral helpers for provider
// compaction. It does not persist or adopt checkpoints.
package contextmanagement

import (
	"fmt"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openai"
)

// Project returns a candidate view beginning with the last Anthropic or
// OpenAI compaction part and retaining all following parts and messages.
// It does not modify the input or adopt the candidate. Pass conversation
// history without system messages and add the system prompt separately.
// The host must establish that the provider block is complete and accepted,
// and that its boundary is appropriate, before using this view. An invalid
// newest block is an error; it is never silently skipped in favour of an
// older boundary. With no block, found is false and history is unchanged.
func Project(history fantasy.Prompt) (view fantasy.Prompt, found bool, err error) {
	for i := len(history) - 1; i >= 0; i-- {
		for j := len(history[i].Content) - 1; j >= 0; j-- {
			part, ok := fantasy.AsMessagePart[fantasy.ReasoningPart](history[i].Content[j])
			if !ok {
				continue
			}
			if m := anthropic.GetCompactionMetadata(part.Options()); m != nil {
				_, err = (anthropic.CompactionCheckpoint{Text: part.Text, Block: m.Block, Beta: m.Beta}).ReasoningPart()
			} else if m := openai.GetCompactionMetadata(part.Options()); m != nil {
				_, err = (openai.CompactionCheckpoint{Item: m.Item}).ReasoningPart()
			} else {
				continue
			}
			if err != nil {
				return nil, false, fmt.Errorf("context management: invalid boundary: %w", err)
			}
			view = append(fantasy.Prompt(nil), history[i:]...)
			view[0].Content = append([]fantasy.MessagePart(nil), history[i].Content[j:]...)
			return view, true, nil
		}
	}
	return append(fantasy.Prompt(nil), history...), false, nil
}
