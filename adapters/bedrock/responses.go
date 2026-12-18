package bedrock

import (
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/transport"
)

// NewResponses returns a Responses API client for Bedrock's
// OpenAI-compatible endpoint in region (empty means the Authorizer's signing
// region when it exposes one, as awsauth.Auth does, then AWS_REGION,
// AWS_DEFAULT_REGION, then us-east-1). It serves OpenAI's GPT models
// through inference profiles ("global.openai.gpt-6-luna",
// "us.openai.gpt-6-sol"); gpt-oss is served only on NewChatCompletions.
// Streams end with "data: [DONE]" and errors are OpenAI-shaped, both of
// which responses handles unaided.
// An explicit region must match the region the Authorizer signs for:
// the request goes to region's host while the signature covers the
// Authorizer's region, and Bedrock rejects the mismatch.
func NewResponses(region string, auth transport.Authorizer) *responses.Client {
	return &responses.Client{Transport: transport.Client{BaseURL: BaseURL(regionOf(region, auth)) + chatPath, Auth: auth}}
}
