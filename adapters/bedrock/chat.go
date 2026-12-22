package bedrock

import (
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

// chatPath is Bedrock's OpenAI-compatible endpoint, relative to BaseURL.
const chatPath = "/openai/v1"

// NewChatCompletions returns a Chat Completions client for Bedrock's
// OpenAI-compatible endpoint in region, which may be empty (see the package
// doc). It serves the open-weight models (openai.gpt-oss-*, qwen.qwen3-*);
// SigV4 signs with service "bedrock" here too. Errors are OpenAI-shaped, so
// chatcompletions classifies them unaided.
func NewChatCompletions(region string, auth transport.Authorizer) *chatcompletions.Client {
	return &chatcompletions.Client{
		Transport: transport.Client{BaseURL: BaseURL(regionOf(region, auth)) + chatPath, Auth: auth},
		Adapter:   chatcompletions.Adapter{Name: Name},
	}
}
