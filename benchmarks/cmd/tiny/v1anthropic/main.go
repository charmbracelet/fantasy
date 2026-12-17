// Command v1anthropic makes one streaming call with fantasy v1.
package main

import (
	"context"
	"os"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
)

func main() {
	p, err := anthropic.New(anthropic.WithBaseURL(os.Args[1]), anthropic.WithAPIKey("x"))
	if err != nil {
		panic(err)
	}
	m, err := p.LanguageModel(context.Background(), "m")
	if err != nil {
		panic(err)
	}
	s, err := m.Stream(context.Background(), fantasy.Call{Prompt: fantasy.Prompt{fantasy.NewUserMessage("hi")}})
	if err != nil {
		panic(err)
	}
	for part := range s {
		os.Stdout.WriteString(part.Delta)
	}
}
