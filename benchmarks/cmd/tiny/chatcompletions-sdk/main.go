// Command chatcompletions-sdk is a size program: one streaming call with
// openai-go v3 Chat Completions.
package main

import (
	"context"
	"os"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

func main() {
	c := openai.NewClient(option.WithBaseURL(os.Args[1]+"/v1"), option.WithAPIKey("x"))
	s := c.Chat.Completions.NewStreaming(context.Background(), openai.ChatCompletionNewParams{
		Model: "m", MaxTokens: openai.Int(64), Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
	})
	defer s.Close()
	for s.Next() {
		for _, ch := range s.Current().Choices {
			os.Stdout.WriteString(ch.Delta.Content)
		}
	}
	if err := s.Err(); err != nil {
		panic(err)
	}
	os.Stdout.WriteString("\n")
}
