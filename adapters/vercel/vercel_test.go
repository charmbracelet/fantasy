package vercel_test

import (
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/vercel"
	"charm.land/fantasy/v2/internal/gateway/gatewaytest"
)

func TestCassettes(t *testing.T) {
	gatewaytest.Run(t, gatewaytest.Target{
		Gateway: vercel.Name,
		Dirs:    []string{"TestVercelCommon", "TestVercelCommonWithAnthropicCache", "TestVercelThinking"},
		Known:   known,
		New: func(baseURL string, rt http.RoundTripper) fantasy.Model {
			c := vercel.New("key")
			if c.Transport.BaseURL != baseURL {
				t.Fatalf("BaseURL %q, recorded %q", c.Transport.BaseURL, baseURL)
			}
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
	})
}

// known explains where v1's replay lost reasoning that we keep.
func known(d string) string {
	switch {
	case strings.HasPrefix(d, gatewaytest.DiffEncryptedDropped):
		return d + ": v1 matched xAI by the model prefix xai/, not OpenRouter's x-ai/"
	case strings.HasPrefix(d, gatewaytest.DiffTextDropped):
		return d + ": v1 replayed this block without its text"
	case strings.HasPrefix(d, gatewaytest.DiffTextHead):
		return d + ": v1 opened unknown-format reasoning without its first text"
	case strings.HasPrefix(d, gatewaytest.DiffShape):
		return d
	}
	return ""
}
