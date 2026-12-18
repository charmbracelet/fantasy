// Package anthropic adapts fantasy v1's anthropic provider.
package anthropic

import (
	"net/http"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"

	"charm.land/fantasy/v2/benchmarks/libs"
	v1 "charm.land/fantasy/v2/benchmarks/libs/v1"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Lib is v1 anthropic on Messages.
func Lib() libs.Lib {
	return v1.Lib("anthropic", bf.Messages, "m", func(base string, hc *http.Client) (fantasy.Provider, error) {
		return anthropic.New(anthropic.WithBaseURL(base), anthropic.WithAPIKey("x"), anthropic.WithHTTPClient(hc))
	})
}
