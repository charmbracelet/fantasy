package azure_test

import (
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/azure"
	"charm.land/fantasy/v2/internal/gateway/gatewaytest"
)

func TestBaseURL(t *testing.T) {
	const want = "https://res-1.openai.azure.com/openai/v1"
	for in, out := range map[string]string{
		"res-1":                          want,
		"res-1.openai.azure.com":         want,
		"https://res-1.openai.azure.com": want,
		// A resource name with a slash after it is still the resource.
		"res-1/":                     want,
		"res-1//":                    want,
		"res-1/openai/deployments/d": want,
		"https://res-1.openai.azure.com/openai/v1/":                                             want,
		"https://res-1.cognitiveservices.azure.com/openai/deployments/d?api-version=2025-01-01": want,
		"https://res-1.openai.azure.com/":                                                       want,
		"https://res-1.cognitiveservices.azure.com/openai/v1":                                   want,
		"https://res-1.services.ai.azure.com/api/projects/p":                                    want,
		"res-1.services.ai.azure.com":                                                           want,
		"https://proxy.example.com/azure/":                                                      "https://proxy.example.com/azure",
		"https://proxy.example.com/azure//":                                                     "https://proxy.example.com/azure",
		"proxy.example.com/v1":                                                                  "https://proxy.example.com/v1",
		"http://localhost:8080/openai/v1":                                                       "http://localhost:8080/openai/v1",
		"https://a.b.openai.azure.com":                                                          "https://a.b.openai.azure.com",
		"https://res_1.openai.azure.com":                                                        "https://res_1.openai.azure.com",
	} {
		if got := azure.BaseURL(in); got != out {
			t.Errorf("BaseURL(%q) = %q, want %q", in, got, out)
		}
	}
}

func TestCassettes(t *testing.T) {
	gatewaytest.Run(t, gatewaytest.Target{
		Dirs: []string{"TestAzureCommon", "TestAzureThinking"},
		New: func(baseURL string, rt http.RoundTripper) fantasy.Model {
			c := azure.New("fantasy-playground-resource", "key")
			if c.Transport.BaseURL != baseURL {
				t.Fatalf("BaseURL %q, recorded %q", c.Transport.BaseURL, baseURL)
			}
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		Header: func(t testing.TB, h http.Header) {
			if h.Get("Api-Key") != "key" || h.Get("Authorization") != "" {
				t.Errorf("auth headers: Api-Key %q, Authorization %q", h.Get("Api-Key"), h.Get("Authorization"))
			}
		},
	})
}
