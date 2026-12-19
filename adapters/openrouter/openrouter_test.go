package openrouter_test

import (
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/openrouter"
	"charm.land/fantasy/v2/internal/gateway/gatewaytest"
)

func TestCassettes(t *testing.T) {
	gatewaytest.Run(t, gatewaytest.Target{
		Gateway: openrouter.Name,
		Dirs:    []string{"TestOpenRouterCommon", "TestOpenRouterCommonWithAnthropicCache", "TestOpenRouterThinking"},
		Known:   known,
		New: func(baseURL string, rt http.RoundTripper) fantasy.Model {
			c := openrouter.New("key")
			if c.Transport.BaseURL != baseURL {
				t.Fatalf("BaseURL %q, recorded %q", c.Transport.BaseURL, baseURL)
			}
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		Header: func(t testing.TB, h http.Header) {
			if h.Get("Authorization") != "Bearer key" {
				t.Errorf("Authorization %q", h.Get("Authorization"))
			}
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

// TestNoKey: an empty key sends no Authorization header, as
// chatcompletions.New(baseURL, "") does; before, it sent "Bearer ".
func TestNoKey(t *testing.T) {
	rt := &capture{}
	c := openrouter.New("")
	c.Transport.HTTP = &http.Client{Transport: rt}
	req := &fantasy.Request{Model: "m", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	if _, ok := rt.req.Header["Authorization"]; ok {
		t.Errorf("empty key sent Authorization %q", rt.req.Header.Get("Authorization"))
	}
}
