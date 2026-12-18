package codex

import (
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
	m := New("tok", "acct")
	m.HTTP = &http.Client{Transport: &c}
	_, err := fantasy.Generate(t.Context(), m, &fantasy.Request{Model: "gpt-6-luna", MaxTokens: 100, Messages: []fantasy.Message{fantasy.User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	h := c.req.Header
	if c.req.URL.String() != BaseURL+"/responses" || h.Get("Authorization") != "Bearer tok" || h.Get("Chatgpt-Account-Id") != "acct" || h.Get("Originator") == "" {
		t.Errorf("%s %v", c.req.URL, h)
	}
	if c.body["max_output_tokens"] != 100.0 || c.body["store"] != false || c.body["stream"] != true {
		t.Errorf("body %v", c.body)
	}
}

func TestRejected(t *testing.T) {
	yes, temp := true, 0.5
	for param, r := range map[string]fantasy.Request{
		"store":       {Options: []fantasy.Option{&responses.Options{Store: &yes}}},
		"temperature": {Temperature: &temp},
		"top_p":       {TopP: &temp},
		"user":        {Options: []fantasy.Option{&responses.Options{User: "u"}}},
	} {
		var c capture
		m := New("tok", "acct")
		m.HTTP = &http.Client{Transport: &c}
		r.Model = "m"
		_, err := fantasy.Generate(t.Context(), m, &r)
		if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != param || c.req != nil {
			t.Errorf("%s: %v", param, err)
		}
	}
}
