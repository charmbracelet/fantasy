package fantasy_test

import (
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/openrouter"
)

// TestSanitizeGatewayReasoning: Claude reasoning signed through OpenRouter
// survives Sanitize for OpenRouter and is replayed, and no other target
// gets the signature.
func TestSanitizeGatewayReasoning(t *testing.T) {
	const model = "anthropic/claude-sonnet-4.5"
	m := openrouter.New("key")
	var sent string
	m.Transport.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		sent = string(b)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"id":"g","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))}, nil
	})}
	producer := openrouter.Producer(openrouter.FormatAnthropic, model)
	msgs := []fantasy.Message{
		fantasy.User("q"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "think", Signature: []byte("SIGNED"), Producer: producer}},
			{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer + "#tag", Type: "x", Data: []byte(`{}`)}},
			fantasy.TextPart("a"),
		}},
		fantasy.User("r"),
	}
	d := m.Describe()
	for _, md := range []string{model, ""} {
		if got := fantasy.Sanitize(msgs, d.Provider, md); !reflect.DeepEqual(got, msgs) {
			t.Fatalf("Sanitize(%q, %q) changed the history: %+v", d.Provider, md, got[1].Parts)
		}
	}
	req := &fantasy.Request{Model: model, Messages: fantasy.Sanitize(msgs, d.Provider, model)}
	if _, err := fantasy.Generate(t.Context(), m, req); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent, `"signature":"SIGNED"`) {
		t.Errorf("signature not replayed: %s", sent)
	}
	for _, target := range [][2]string{
		{"vercel", model},
		{"openrouter", "anthropic/claude-opus-4"},
		{"messages", model},
		{d.API, model},
		{openrouter.FormatAnthropic, model},
	} {
		got := fantasy.Sanitize(msgs, target[0], target[1])
		for _, p := range got[1].Parts {
			if p.Kind == fantasy.PartProvider || p.Reasoning != nil && p.Reasoning.Signature != nil {
				t.Errorf("Sanitize(%q, %q) kept a foreign %v", target[0], target[1], p.Kind)
			}
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
