// Command messages-sdk is a size program: one streaming call with
// anthropic-sdk-go.
package main

import (
	"context"
	"os"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

func main() {
	c := anthropic.NewClient(option.WithBaseURL(os.Args[1]), option.WithAPIKey("x"))
	s := c.Messages.NewStreaming(context.Background(), anthropic.MessageNewParams{
		Model: "m", MaxTokens: 64, Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hi"))},
	})
	defer s.Close()
	for s.Next() {
		if d, ok := s.Current().AsAny().(anthropic.ContentBlockDeltaEvent); ok {
			os.Stdout.WriteString(d.Delta.Text)
		}
	}
	if err := s.Err(); err != nil {
		panic(err)
	}
	os.Stdout.WriteString("\n")
}
