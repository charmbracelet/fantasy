package bedrock

import (
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/transport"
)

// NewResponses returns a Responses API client for Bedrock's
// OpenAI-compatible endpoint in region, which may be empty (see the package
// doc). It serves OpenAI's GPT models through inference profiles
// ("global.openai.gpt-6-luna", "us.openai.gpt-6-sol"); gpt-oss is served
// only on NewChatCompletions. Streams end with "data: [DONE]" and errors
// are OpenAI-shaped, both of which responses handles unaided.
func NewResponses(region string, auth transport.Authorizer) *responses.Client {
	return &responses.Client{
		Transport: transport.Client{BaseURL: BaseURL(regionOf(region, auth)) + chatPath, Auth: auth},
		Adapter:   responses.Adapter{Name: Name},
	}
}
