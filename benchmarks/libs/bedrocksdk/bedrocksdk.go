// Package bedrocksdk adapts aws-sdk-go-v2's bedrockruntime ConverseStream,
// signed with SigV4 from static credentials.
package bedrocksdk

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Lib is aws-sdk-go-v2 bedrockruntime.
func Lib() libs.Lib {
	return libs.Lib{Name: "aws-sdk-go-v2 bedrockruntime", API: bf.Converse, Role: libs.RoleSDK, New: func(base string, hc *http.Client) libs.Client {
		return client{bedrockruntime.New(bedrockruntime.Options{
			Region:           "us-east-1",
			Credentials:      aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "secret", "")),
			HTTPClient:       hc,
			BaseEndpoint:     aws.String(base),
			RetryMaxAttempts: 1,
		})}
	}}
}

type client struct{ c *bedrockruntime.Client }

func decode(raw string) map[string]any {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		panic(err)
	}
	return m
}

func (client) Tools(tools []bf.Tool) any {
	if len(tools) == 0 {
		return (*types.ToolConfiguration)(nil)
	}
	// No ToolChoice: auto is the default, and fantasy v2 leaves it out.
	tc := &types.ToolConfiguration{}
	for _, t := range tools {
		tc.Tools = append(tc.Tools, &types.ToolMemberToolSpec{Value: types.ToolSpecification{
			Name: aws.String(t.Name), Description: aws.String(t.Description),
			InputSchema: &types.ToolInputSchemaMemberJson{Value: document.NewLazyDocument(decode(t.Schema))},
		}})
	}
	return tc
}

func (client) Build(c *bf.Conv, tools any) any {
	in := &bedrockruntime.ConverseStreamInput{
		ModelId:         aws.String("us.anthropic.claude-haiku-4-5-20251001-v1:0"),
		InferenceConfig: &types.InferenceConfiguration{MaxTokens: aws.Int32(int32(c.MaxTokens))},
		ToolConfig:      tools.(*types.ToolConfiguration),
	}
	if c.System != "" {
		in.System = []types.SystemContentBlock{&types.SystemContentBlockMemberText{Value: c.System}}
	}
	for _, m := range c.Messages {
		switch m.Role {
		case "user":
			in.Messages = append(in.Messages, types.Message{Role: types.ConversationRoleUser, Content: []types.ContentBlock{&types.ContentBlockMemberText{Value: m.Text}}})
		case "assistant":
			msg := types.Message{Role: types.ConversationRoleAssistant}
			if m.Text != "" {
				msg.Content = append(msg.Content, &types.ContentBlockMemberText{Value: m.Text})
			}
			for _, tc := range m.Calls {
				msg.Content = append(msg.Content, &types.ContentBlockMemberToolUse{Value: types.ToolUseBlock{
					ToolUseId: aws.String(tc.ID), Name: aws.String(tc.Name), Input: document.NewLazyDocument(decode(tc.Args)),
				}})
			}
			in.Messages = append(in.Messages, msg)
		case "tool":
			in.Messages = append(in.Messages, types.Message{Role: types.ConversationRoleUser, Content: []types.ContentBlock{&types.ContentBlockMemberToolResult{Value: types.ToolResultBlock{
				ToolUseId: aws.String(m.Result.CallID),
				Content:   []types.ToolResultContentBlock{&types.ToolResultContentBlockMemberText{Value: m.Result.Text}},
			}}}})
		}
	}
	return in
}

func (c client) Send(ctx context.Context, req any, first func()) (bf.Result, error) {
	out, err := c.c.ConverseStream(ctx, req.(*bedrockruntime.ConverseStreamInput))
	if err != nil {
		return bf.Result{}, err
	}
	s := out.GetStream()
	defer s.Close()
	f := libs.Once{F: first}
	var text, reasoning strings.Builder
	var calls []bf.Call
	var args []strings.Builder
	for ev := range s.Events() {
		switch v := ev.(type) {
		case *types.ConverseStreamOutputMemberContentBlockStart:
			if tu, ok := v.Value.Start.(*types.ContentBlockStartMemberToolUse); ok {
				calls = append(calls, bf.Call{ID: aws.ToString(tu.Value.ToolUseId), Name: aws.ToString(tu.Value.Name)})
				args = append(args, strings.Builder{})
			}
		case *types.ConverseStreamOutputMemberContentBlockDelta:
			switch d := v.Value.Delta.(type) {
			case *types.ContentBlockDeltaMemberText:
				f.Do()
				text.WriteString(d.Value)
			case *types.ContentBlockDeltaMemberReasoningContent:
				if t, ok := d.Value.(*types.ReasoningContentBlockDeltaMemberText); ok {
					f.Do()
					reasoning.WriteString(t.Value)
				}
			case *types.ContentBlockDeltaMemberToolUse:
				if len(args) > 0 {
					args[len(args)-1].WriteString(aws.ToString(d.Value.Input))
				}
			}
		}
	}
	if err := s.Err(); err != nil {
		return bf.Result{}, err
	}
	for i := range calls {
		calls[i].Args = args[i].String()
	}
	return bf.Result{Text: text.String(), Reasoning: reasoning.String(), Calls: calls}, nil
}
