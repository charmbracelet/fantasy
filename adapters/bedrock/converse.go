package bedrock

import (
	"cmp"
	"io"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// NewConverse returns a Converse client for Bedrock in region (empty means
// AWS_REGION, AWS_DEFAULT_REGION, then us-east-1). Converse serves every
// Bedrock chat model (Claude, Nova, Llama, Mistral, DeepSeek, ...) with
// one request shape; model ids go in fantasy.Request.Model as Bedrock
// names them, e.g. "us.amazon.nova-micro-v1:0".
func NewConverse(region string, auth transport.Authorizer) *converse.Client {
	return &converse.Client{
		Client:  transport.Client{BaseURL: BaseURL(cmp.Or(region, Region())), Auth: auth},
		Adapter: ConverseAdapter(),
	}
}

// ConverseAdapter returns the Bedrock hooks for a converse.Client built by
// hand: eventstream framing and AWS error classification. Errors report
// API "converse", as the client's own do.
func ConverseAdapter() converse.Adapter {
	return converse.Adapter{Events: converseEvents, Error: converseStatus}
}

func converseEvents(body io.Reader) sse.Source {
	d := NewEventDecoder(body)
	d.api = converse.API
	return d
}

func converseStatus(se *transport.StatusError) *fantasy.Error {
	fe := ClassifyStatus(se)
	fe.API = converse.API
	return fe
}
