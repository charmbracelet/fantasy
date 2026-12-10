// Package contextmanagement offers host-neutral helpers for provider
// compaction. It does not persist or adopt checkpoints.
package contextmanagement

import (
	"fmt"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openai"
)

// Project returns a candidate view beginning with the latest compaction part
// and retaining all following parts and messages. Pass anthropic.Name for a
// destination that accepts Anthropic compaction blocks or openai.Name for
// OpenAI Responses. If the latest block belongs to a different provider, or
// there is no block, found is false and the view retains the entire history.
// Project leaves the input unchanged. Pass conversation history without
// system messages and add the system prompt separately.
// The host must establish that the provider block is complete and accepted,
// and that its boundary is appropriate, before using this view. An invalid
// latest block for the destination returns an error.
func Project(history fantasy.Prompt, destination string) (view fantasy.Prompt, found bool, err error) {
	for i := len(history) - 1; i >= 0; i-- {
		for j := len(history[i].Content) - 1; j >= 0; j-- {
			part, ok := fantasy.AsMessagePart[fantasy.ReasoningPart](history[i].Content[j])
			if !ok {
				continue
			}
			var provider string
			if m := anthropic.GetCompactionMetadata(part.Options()); m != nil {
				provider = anthropic.Name
				_, err = (anthropic.CompactionCheckpoint{Text: part.Text, Block: m.Block, Beta: m.Beta}).ReasoningPart()
			} else if m := openai.GetCompactionMetadata(part.Options()); m != nil {
				provider = openai.Name
				_, err = (openai.CompactionCheckpoint{Item: m.Item}).ReasoningPart()
			} else {
				continue
			}
			if provider != destination {
				return append(fantasy.Prompt(nil), history...), false, nil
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
