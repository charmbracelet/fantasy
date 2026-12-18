// Package openai adapts fantasy v1's openai provider on the Responses API.
package openai

import (
	"net/http"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"

	"charm.land/fantasy/v2/benchmarks/libs"
	v1 "charm.land/fantasy/v2/benchmarks/libs/v1"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Lib is v1 openai with the Responses API forced on for every model.
func Lib() libs.Lib {
	return v1.Lib("openai (responses)", bf.Responses, "m", func(base string, hc *http.Client) (fantasy.Provider, error) {
		return openai.New(openai.WithBaseURL(base+"/v1"), openai.WithAPIKey("x"), openai.WithHTTPClient(hc),
			openai.WithUseResponsesAPI(), openai.WithResponsesAPIFunc(func(string) bool { return true }))
	})
}
