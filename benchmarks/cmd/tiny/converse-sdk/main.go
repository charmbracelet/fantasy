// Command converse-sdk is a size program: one ConverseStream call with
// aws-sdk-go-v2 bedrockruntime, static credentials.
package main

import (
	"context"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

func main() {
	c := bedrockruntime.New(bedrockruntime.Options{
		Region:       "us-east-1",
		Credentials:  aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "secret", "")),
		BaseEndpoint: aws.String(os.Args[1]),
	})
	out, err := c.ConverseStream(context.Background(), &bedrockruntime.ConverseStreamInput{
		ModelId:         aws.String("us.anthropic.claude-haiku-4-5-20251001-v1:0"),
		InferenceConfig: &types.InferenceConfiguration{MaxTokens: aws.Int32(64)},
		Messages:        []types.Message{{Role: types.ConversationRoleUser, Content: []types.ContentBlock{&types.ContentBlockMemberText{Value: "hi"}}}},
	})
	if err != nil {
		panic(err)
	}
	s := out.GetStream()
	defer s.Close()
	for ev := range s.Events() {
		if d, ok := ev.(*types.ConverseStreamOutputMemberContentBlockDelta); ok {
			if t, ok := d.Value.Delta.(*types.ContentBlockDeltaMemberText); ok {
				os.Stdout.WriteString(t.Value)
			}
		}
	}
	if err := s.Err(); err != nil {
		panic(err)
	}
	os.Stdout.WriteString("\n")
}
