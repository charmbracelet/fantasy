// Command responses-v1 is a size program: one streaming call with fantasy v1 (openai, Responses API).
package main

import (
	"context"
	"os"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"
)

func main() {
	p, err := openai.New(openai.WithBaseURL(os.Args[1]+"/v1"), openai.WithAPIKey("x"), openai.WithUseResponsesAPI(), openai.WithResponsesAPIFunc(func(string) bool { return true }))
	if err != nil {
		panic(err)
	}
	m, err := p.LanguageModel(context.Background(), "m")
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
