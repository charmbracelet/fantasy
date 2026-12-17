// Command v1openaicompat makes one streaming call with fantasy v1.
package main

import (
	"context"
	"os"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openaicompat"
)

func main() {
	p, err := openaicompat.New(openaicompat.WithBaseURL(os.Args[1]+"/v1"), openaicompat.WithAPIKey("x"))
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
