// Package openaicompat adapts fantasy v1's openaicompat provider.
package openaicompat

import (
	"net/http"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openaicompat"

	"charm.land/fantasy/v2/benchmarks/libs"
	v1 "charm.land/fantasy/v2/benchmarks/libs/v1"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

func provider(base string, hc *http.Client) (fantasy.Provider, error) {
	return openaicompat.New(openaicompat.WithBaseURL(base+"/v1"), openaicompat.WithAPIKey("x"), openaicompat.WithHTTPClient(hc))
}

// Lib is v1 openaicompat on chat completions.
func Lib() libs.Lib { return v1.Lib("openaicompat", bf.ChatCompletions, "m", provider) }

// Agent is v1's agent on openaicompat.
func Agent() libs.AgentLib { return v1.Agent("openaicompat", bf.ChatCompletions, provider) }
