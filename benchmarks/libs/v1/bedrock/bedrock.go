// Package bedrock adapts fantasy v1's bedrock provider: Anthropic Messages
// over InvokeModelWithResponseStream with a Bedrock API key. v1 has no
// Converse client, so it is compared on the invoke wire.
package bedrock

import (
	"net/http"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/bedrock"

	"charm.land/fantasy/v2/benchmarks/libs"
	v1 "charm.land/fantasy/v2/benchmarks/libs/v1"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Lib is v1 bedrock.
func Lib() libs.Lib {
	return v1.Lib("bedrock (invoke)", bf.Invoke, "us.anthropic.claude-haiku-4-5-20251001-v1:0", func(base string, hc *http.Client) (fantasy.Provider, error) {
		return bedrock.New(bedrock.WithBaseURL(base), bedrock.WithAPIKey("x"), bedrock.WithHTTPClient(hc), bedrock.WithRegion("us-east-1"))
	})
}
