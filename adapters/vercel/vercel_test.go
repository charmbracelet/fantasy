package vercel_test

import (
	"io"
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

// headerRT keeps the headers of the request and answers one chunk.
type headerRT struct{ header http.Header }

func (h *headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	h.header = r.Header
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader("data: {\"id\":\"g\",\"model\":\"m\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")), Request: r}, nil
}

// TestNoKey: an empty key sends no Authorization header, as
// chatcompletions.New(baseURL, "") does; before, it sent "Bearer ".
func TestNoKey(t *testing.T) {
	rt := &headerRT{}
	c := vercel.New("")
	c.Transport.HTTP = &http.Client{Transport: rt}
	req := &fantasy.Request{Model: "m", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	if _, ok := rt.header["Authorization"]; ok {
		t.Errorf("empty key sent Authorization %q", rt.header.Get("Authorization"))
	}
}
