// Package google adapts fantasy v1's google provider (Gemini API).
package google

import (
	"net/http"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/google"

	"charm.land/fantasy/v2/benchmarks/libs"
	v1 "charm.land/fantasy/v2/benchmarks/libs/v1"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Lib is v1 google on generateContent.
func Lib() libs.Lib {
	return v1.Lib("google", bf.GenerateContent, "m", func(base string, hc *http.Client) (fantasy.Provider, error) {
		return google.New(google.WithBaseURL(base), google.WithGeminiAPIKey("x"), google.WithHTTPClient(hc))
	})
}
