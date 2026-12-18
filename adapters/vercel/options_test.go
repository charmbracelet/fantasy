package vercel_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/vercel"
)

type capture struct{ body []byte }

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.body, _ = io.ReadAll(r.Body)
	body := "data: {\"id\":\"g\",\"model\":\"m\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestOptions(t *testing.T) {
	yes := true
	rt := &capture{}
	c := vercel.New("k")
	c.HTTP = &http.Client{Transport: rt}
	req := &fantasy.Request{Model: "openai/gpt-5", Messages: []fantasy.Message{fantasy.User("hi")},
		Reasoning: &fantasy.ReasoningConfig{},
		Options: []fantasy.Option{&vercel.Options{Gateway: &vercel.Gateway{
			Order: []string{"vertex", "anthropic"}, Models: []string{"openai/gpt-5-mini"}, ZeroDataRetention: &yes}}}}
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	var m map[string]jsontext.Value
	if err := json.Unmarshal(rt.body, &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"reasoning":       `{"enabled":true}`,
		"providerOptions": `{"gateway":{"order":["vertex","anthropic"],"models":["openai/gpt-5-mini"],"zeroDataRetention":true}}`,
		"usage":           "",
	}
	for k, v := range want {
		if string(m[k]) != v {
			t.Errorf("%s: got %s, want %s", k, m[k], v)
		}
	}
}
