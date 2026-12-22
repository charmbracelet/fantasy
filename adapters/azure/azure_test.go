package azure_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/azure"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/internal/gateway/gatewaytest"
	"charm.land/fantasy/v2/transport"
)

func TestBaseURL(t *testing.T) {
	const want = "https://res-1.openai.azure.com/openai/v1"
	for in, out := range map[string]string{
		"res-1":                          want,
		"res-1.openai.azure.com":         want,
		"https://res-1.openai.azure.com": want,
		// The scheme may be written in any case.
		"HTTPS://res-1.openai.azure.com":                     want,
		"Https://res-1.services.ai.azure.com/api/projects/p": want,
		// A single label with a path is a host and path, not a resource.
		"res-1/":                     "https://res-1",
		"res-1//":                    "https://res-1",
		"res-1/openai/deployments/d": "https://res-1/openai/deployments/d",
		"localhost/v1":               "https://localhost/v1",
		"proxy/v1":                   "https://proxy/v1",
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
		"HTTP://localhost:8080/openai/v1":                                                       "HTTP://localhost:8080/openai/v1",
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
			c := azure.NewChatCompletions("fantasy-playground-resource", azure.APIKey("key"))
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

// capture keeps the headers of the last request and answers with body.
type capture struct {
	header http.Header
	body   string
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	c.header = r.Header
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(c.body)), Request: r}, nil
}

// TestNoAPIKey: an empty key sends no Api-Key header at all, as the api
// packages' New("") does; before, it sent an empty one.
func TestNoAPIKey(t *testing.T) {
	for _, tc := range []struct {
		name string
		new  func(key string) fantasy.Model
		body string
	}{
		{"chat", func(key string) fantasy.Model { return azure.NewChatCompletions("res-1", azure.APIKey(key)) },
			"data: {\"id\":\"r\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"},
		{"responses", func(key string) fantasy.Model { return azure.NewResponses("res-1", azure.APIKey(key)) },
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"model\":\"m\",\"status\":\"completed\"}}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"", "k"} {
				rt := &capture{body: tc.body}
				m := tc.new(key)
				switch c := m.(type) {
				case *chatcompletions.Client:
					c.Transport.HTTP = &http.Client{Transport: rt}
				case *responses.Client:
					c.Transport.HTTP = &http.Client{Transport: rt}
				}
				req := &fantasy.Request{Model: "d", MaxTokens: 16, Messages: []fantasy.Message{fantasy.User("hi")}}
				if _, err := fantasy.Generate(t.Context(), m, req); err != nil {
					t.Fatal(err)
				}
				want := ""
				if key != "" {
					want = key
				}
				if got := rt.header.Get("Api-Key"); got != want {
					t.Errorf("key %q: Api-Key %q, want %q", key, got, want)
				}
				if _, ok := rt.header["Api-Key"]; ok != (key != "") {
					t.Errorf("key %q: Api-Key present %v", key, ok)
				}
			}
		})
	}
}

// TestBearerAuth: an Entra ID token goes out as a bearer token, with no
// Api-Key beside it.
func TestBearerAuth(t *testing.T) {
	rt := &capture{body: "data: {\"id\":\"r\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"}
	c := azure.NewChatCompletions("res-1", transport.Bearer("entra"))
	c.Transport.HTTP = &http.Client{Transport: rt}
	if _, err := fantasy.Text(t.Context(), c, &fantasy.Request{Model: "d", Messages: []fantasy.Message{fantasy.User("hi")}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := rt.header["Api-Key"]; ok || rt.header.Get("Authorization") != "Bearer entra" {
		t.Errorf("headers %v", rt.header)
	}
}

// TestBaseURLHostCaseAndPort: hosts match in any case, with a port or a
// query.
func TestBaseURLHostCaseAndPort(t *testing.T) {
	const want = "https://res.openai.azure.com/openai/v1"
	for _, in := range []string{
		"https://RES.OpenAI.Azure.com",
		"RES.OPENAI.AZURE.COM",
		"https://res.openai.azure.com:443",
		"res.openai.azure.com:443/openai/v1",
		"https://Res.CognitiveServices.Azure.com:443/openai/deployments/d",
		"https://res.Services.AI.azure.com?api-version=preview",
		"https://res.openai.azure.com:443?api-version=preview",
	} {
		if got := azure.BaseURL(in); got != want {
			t.Errorf("BaseURL(%q) = %q, want %q", in, got, want)
		}
	}
	// Other hosts keep their spelling and port.
	if got := azure.BaseURL("https://Proxy.Example.com:8443/v1"); got != "https://Proxy.Example.com:8443/v1" {
		t.Errorf("proxy: %q", got)
	}
}
