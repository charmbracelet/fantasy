// Command responses-sdk is a size program: one streaming call with
// openai-go v3 Responses.
package main

import (
	"context"
	"os"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
)

func main() {
	c := openai.NewClient(option.WithBaseURL(os.Args[1]+"/v1"), option.WithAPIKey("x"))
	p := responses.ResponseNewParams{Model: "m", MaxOutputTokens: openai.Int(64)}
	p.Input.OfString = openai.String("hi")
	s := c.Responses.NewStreaming(context.Background(), p)
	defer s.Close()
	for s.Next() {
		if ev := s.Current(); ev.Type == "response.output_text.delta" {
			os.Stdout.WriteString(ev.Delta)
		}
	}
	if err := s.Err(); err != nil {
		panic(err)
	}
	os.Stdout.WriteString("\n")
}
