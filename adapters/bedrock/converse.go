package bedrock

import (
	"net/http"

	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// NewConverse returns a Converse client for Bedrock in region (empty means
// the Authorizer's signing region when it exposes one, as awsauth.Auth
// does, then AWS_REGION, AWS_DEFAULT_REGION, then us-east-1). Converse
// serves every Bedrock chat model (Claude, Nova, Llama, Mistral,
// DeepSeek, ...) with one request shape; model ids go in
// fantasy.Request.Model as Bedrock names them, e.g.
// "us.amazon.nova-micro-v1:0".
// An explicit region must match the region the Authorizer signs for:
// the request goes to region's host while the signature covers the
// Authorizer's region, and Bedrock rejects the mismatch.
func NewConverse(region string, auth transport.Authorizer) *converse.Client {
	return &converse.Client{
		Transport: transport.Client{BaseURL: BaseURL(regionOf(region, auth)), Auth: auth},
		Adapter:   ConverseAdapter(),
	}
}

// ConverseAdapter returns the Bedrock hooks for a converse.Client built by
// hand: eventstream framing and AWS error classification.
func ConverseAdapter() converse.Adapter {
	return converse.Adapter{Events: converseEvents, Error: converseStatus}
}

func converseEvents(resp *http.Response) sse.Source {
	d := newDecoder(resp.Body, converse.API)
	d.raw = true
	return d
}

func converseStatus(se *transport.StatusError) error { return classifyStatus(se, converse.API) }
