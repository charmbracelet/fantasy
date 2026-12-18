// Command invoke-v1 is a size program: one streaming call with fantasy v1 (bedrock, InvokeModel).
package main

import (
	"context"
	"os"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/bedrock"
)

func main() {
	p, err := bedrock.New(bedrock.WithBaseURL(os.Args[1]), bedrock.WithAPIKey("x"), bedrock.WithRegion("us-east-1"))
	if err != nil {
		panic(err)
	}
	m, err := p.LanguageModel(context.Background(), "us.anthropic.claude-haiku-4-5-20251001-v1:0")
	if err != nil {
		panic(err)
	}
	s, err := m.Stream(context.Background(), fantasy.Call{Prompt: fantasy.Prompt{fantasy.NewUserMessage("hi")}, MaxOutputTokens: new(int64(64))})
	if err != nil {
		panic(err)
	}
	for part := range s {
		switch part.Type {
		case fantasy.StreamPartTypeError:
			panic(part.Error)
		case fantasy.StreamPartTypeTextDelta:
			os.Stdout.WriteString(part.Delta)
		}
	}
	os.Stdout.WriteString("\n")
}
