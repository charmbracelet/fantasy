package vercel_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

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
	c.Transport.HTTP = &http.Client{Transport: rt}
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

func TestToolCache(t *testing.T) {
	for model, want := range map[string]string{
		"anthropic/claude-sonnet-4": `{"type":"ephemeral","ttl":"1h"}`,
		"openai/gpt-5":              "",
	} {
		rt := &capture{}
		c := vercel.New("k")
		c.Transport.HTTP = &http.Client{Transport: rt}
		req := &fantasy.Request{Model: model, Messages: []fantasy.Message{fantasy.User("hi")}, Tools: []fantasy.ToolSpec{
			{Name: "a", Schema: jsontext.Value(`{"type":"object"}`)},
			{Name: "b", Schema: jsontext.Value(`{"type":"object"}`), Cache: &fantasy.CacheHint{TTL: time.Hour}},
		}}
		if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
			t.Fatal(err)
		}
		var body struct {
			Tools []map[string]jsontext.Value `json:"tools"`
		}
		if err := json.Unmarshal(rt.body, &body); err != nil {
			t.Fatal(err)
		}
		ts := body.Tools
		if len(ts) != 2 || ts[0]["cache_control"] != nil || string(ts[1]["cache_control"]) != want {
			t.Errorf("%s: tools %s", model, ts)
		}
	}
}

// TestProducerSanitizes: ":" and "#" delimit a Producer's parts, so a
// format carrying them is written with "_" in their place, exactly as the
// decoder's producer does; before, Producer("a:b", m) built a Producer
// that split into other parts and never matched on replay.
func TestProducerSanitizes(t *testing.T) {
	for format, safe := range map[string]string{
		vercel.FormatAnthropic:  vercel.FormatAnthropic,
		"anthropic-claude-v1:x": "anthropic-claude-v1_x",
		"a:b#c":                 "a_b_c",
		"##":                    "__",
	} {
		if got, want := vercel.Producer(format, "m"), fantasy.ProducerOf(vercel.Name+"/"+safe, "m"); got != want {
			t.Errorf("Producer(%q) = %q, want %q", format, got, want)
		}
	}
}
