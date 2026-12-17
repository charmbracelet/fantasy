// Command anthropicsdk makes one streaming call with anthropic-sdk-go.
package main

import (
	"context"
	"os"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

func main() {
	c := anthropic.NewClient(option.WithBaseURL(os.Args[1]), option.WithAPIKey("x"))
	s := c.Messages.NewStreaming(context.Background(), anthropic.MessageNewParams{Model: "m", MaxTokens: 64,
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hi"))}})
	for s.Next() {
		os.Stdout.WriteString(s.Current().Delta.Text)
	}
	if err := s.Err(); err != nil {
		panic(err)
	}
}
