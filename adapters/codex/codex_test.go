package codex

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/responses"
)

type capture struct {
	req  *http.Request
	body map[string]any
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	c.req = r
	_ = json.Unmarshal(b, &c.body)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Request: r,
		Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"model\":\"m\",\"status\":\"completed\"}}\n\n"))}, nil
}

func TestNew(t *testing.T) {
	var c capture
	m := New(Config{AccessToken: "tok", AccountID: "acct"})
	m.Transport.HTTP = &http.Client{Transport: &c}
	_, err := fantasy.Generate(t.Context(), m, &fantasy.Request{Model: "gpt-6-luna", MaxTokens: 100, Messages: []fantasy.Message{fantasy.User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	h := c.req.Header
	if c.req.URL.String() != DefaultBaseURL+"/responses" || h.Get("Authorization") != "Bearer tok" || h.Get("Chatgpt-Account-Id") != "acct" || h.Get("Originator") != DefaultOriginator {
		t.Errorf("%s %v", c.req.URL, h)
	}
	if c.body["max_output_tokens"] != 100.0 || c.body["store"] != false || c.body["stream"] != true {
		t.Errorf("body %v", c.body)
	}
}

// TestZeroConfig: a zero Config produces a client without credentials: it
// sends neither Authorization nor Chatgpt-Account-Id, only Originator;
// before, it sent "Bearer " and an empty account id.
func TestZeroConfig(t *testing.T) {
	var c capture
	m := New(Config{})
	m.Transport.HTTP = &http.Client{Transport: &c}
	req := &fantasy.Request{Model: "gpt-6-luna", MaxTokens: 16, Messages: []fantasy.Message{fantasy.User("hi")}}
	if _, err := fantasy.Generate(t.Context(), m, req); err != nil {
		t.Fatal(err)
	}
	h := c.req.Header
	if _, ok := h["Authorization"]; ok {
		t.Errorf("zero config sent Authorization %q", h.Get("Authorization"))
	}
	if _, ok := h["Chatgpt-Account-Id"]; ok {
		t.Errorf("zero config sent Chatgpt-Account-Id %q", h.Get("Chatgpt-Account-Id"))
	}
	if h.Get("Originator") != DefaultOriginator {
		t.Errorf("Originator %q, want %q", h.Get("Originator"), DefaultOriginator)
	}
}

func TestRejected(t *testing.T) {
	yes := true
	var c capture
	m := New(Config{AccessToken: "tok", AccountID: "acct"})
	m.Transport.HTTP = &http.Client{Transport: &c}
	_, err := fantasy.Generate(t.Context(), m, &fantasy.Request{Model: "m", Options: []fantasy.Option{&responses.Options{Store: &yes}}})
	if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != "store" || c.req != nil {
		t.Errorf("store: %v", err)
	}
}

func TestDropped(t *testing.T) {
	temp := 0.5
	for param, r := range map[string]fantasy.Request{
		"temperature": {Temperature: &temp},
		"top_p":       {TopP: &temp},
		"user":        {Options: []fantasy.Option{&responses.Options{User: "u"}}},
	} {
		var c capture
		m := New(Config{AccessToken: "tok", AccountID: "acct"})
		m.Transport.HTTP = &http.Client{Transport: &c}
		r.Model = "m"
		if _, err := fantasy.Generate(t.Context(), m, &r); err != nil {
			t.Fatalf("%s: %v", param, err)
		}
		if _, ok := c.body[param]; ok || c.body["store"] != false {
			t.Errorf("%s: sent %v", param, c.body)
		}
	}
}

// TestDroppedFromExtra: Options.Extra cannot put back what the backend
// refuses, turn off streaming, or reach the caller's map.
func TestDroppedFromExtra(t *testing.T) {
	extra := map[string]jsontext.Value{
		"temperature":       jsontext.Value(`0.5`),
		"top_p":             jsontext.Value(`0.5`),
		"user":              jsontext.Value(`"u"`),
		"safety_identifier": jsontext.Value(`"s"`),
		"max_tool_calls":    jsontext.Value(`3`),
		"stream":            jsontext.Value(`false`),
		"store":             jsontext.Value(`false`),
		"service_tier":      jsontext.Value(`"flex"`),
	}
	var c capture
	m := New(Config{AccessToken: "tok", AccountID: "acct"})
	m.Transport.HTTP = &http.Client{Transport: &c}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}, Options: []fantasy.Option{&responses.Options{Extra: extra}}}
	if _, err := fantasy.Generate(t.Context(), m, req); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"temperature", "top_p", "user", "safety_identifier", "max_tool_calls"} {
		if v, ok := c.body[k]; ok {
			t.Errorf("sent %s %v", k, v)
		}
	}
	if c.body["stream"] != true || c.body["store"] != false || c.body["service_tier"] != "flex" {
		t.Errorf("body %v", c.body)
	}
	if len(extra) != 8 {
		t.Errorf("caller's Extra changed: %v", extra)
	}

	c = capture{}
	req.Options = []fantasy.Option{&responses.Options{Extra: map[string]jsontext.Value{"store": jsontext.Value(`true`)}}}
	_, err := fantasy.Generate(t.Context(), m, req)
	if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.Param != "store" || c.req != nil {
		t.Errorf("Extra store true: %v", err)
	}
}
