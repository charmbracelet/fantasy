package hyper

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
)

type capture struct {
	req    *http.Request
	body   map[string]any
	status int
	resp   string
	header http.Header
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	c.req = r
	c.body = nil
	_ = json.Unmarshal(b, &c.body)
	h := http.Header{"Content-Type": {"text/event-stream"}}
	for k, v := range c.header {
		h[k] = v
	}
	status, body := 200, c.resp
	if c.status != 0 {
		status, h = c.status, http.Header{"Content-Type": {"application/json"}}
	}
	if body == "" {
		body = "data: {\"id\":\"c\",\"model\":\"prism-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	}
	return &http.Response{StatusCode: status, Header: h, Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func generate(t *testing.T, c *capture, req *fantasy.Request) (*fantasy.Response, error) {
	t.Helper()
	m := New("tok")
	m.Transport.HTTP = &http.Client{Transport: c}
	if req.Model == "" {
		req.Model = "prism-flash"
	}
	req.Messages = []fantasy.Message{fantasy.User("hi")}
	return fantasy.Generate(t.Context(), m, req)
}

func TestNew(t *testing.T) {
	var c capture
	if _, err := generate(t, &c, &fantasy.Request{MaxTokens: 50}); err != nil {
		t.Fatal(err)
	}
	if c.req.URL.String() != "https://hyper.charm.land/v1/chat/completions" || c.req.Header.Get("Authorization") != "Bearer tok" {
		t.Errorf("%s %v", c.req.URL, c.req.Header)
	}
	if c.body["max_tokens"] != 50.0 || c.body["stream"] != true || c.body["thinking"] != nil || c.body["reasoning_effort"] != nil {
		t.Errorf("body %v", c.body)
	}
}

// TestNoKey: an empty key sends no Authorization header, as
// chatcompletions.New(baseURL, "") does; before, it sent "Bearer ".
func TestNoKey(t *testing.T) {
	var c capture
	m := New("")
	m.Transport.HTTP = &http.Client{Transport: &c}
	req := &fantasy.Request{Model: "prism-flash", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}
	if _, err := fantasy.Generate(t.Context(), m, req); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.req.Header["Authorization"]; ok {
		t.Errorf("empty key sent Authorization %q", c.req.Header.Get("Authorization"))
	}
}

func TestPrepareReasoning(t *testing.T) {
	tests := []struct {
		effort   fantasy.Effort
		extra    map[string]jsontext.Value
		wire     any
		thinking any
	}{
		{fantasy.EffortAuto, nil, nil, nil},
		{fantasy.EffortNone, nil, "none", false},
		{fantasy.EffortMinimal, nil, "low", true},
		{fantasy.EffortLow, nil, "low", true},
		{fantasy.EffortMedium, nil, "high", true},
		{fantasy.EffortHigh, nil, "high", true},
		{fantasy.EffortXHigh, nil, "max", true},
		{fantasy.EffortMax, nil, "max", true},
		{fantasy.EffortLow, map[string]jsontext.Value{"thinking": jsontext.Value("false")}, "low", false},
	}
	for _, tt := range tests {
		var c capture
		if _, err := generate(t, &c, &fantasy.Request{Reasoning: &fantasy.ReasoningConfig{Effort: tt.effort}, Options: []fantasy.Option{&chatcompletions.Options{Extra: tt.extra}}}); err != nil {
			t.Fatal(err)
		}
		if c.body["reasoning_effort"] != tt.wire || c.body["thinking"] != tt.thinking {
			t.Errorf("effort %v: body %v", tt.effort, c.body)
		}
	}
}

func TestPrism(t *testing.T) {
	c := capture{header: http.Header{
		"X-Prism-Model-Id":          {"qwen3.8-flash"},
		"X-Prism-Model-Name":        {"Qwen3.8-Flash"},
		"X-Prism-Model-Effort-Id":   {"high"},
		"X-Prism-Model-Effort-Name": {"High"},
		"X-Prism-Dollar-Savings":    {"0.0042"},
	}}
	r, err := generate(t, &c, &fantasy.Request{})
	if err != nil {
		t.Fatal(err)
	}
	r.Info.Trailer = http.Header{"X-Prism-Hypercredit-Savings": {"0.084"}}
	route, ok := Prism(r.Info)
	if !ok || route.ModelID != "qwen3.8-flash" || route.ModelName != "Qwen3.8-Flash" || route.EffortID != "high" || route.EffortName != "High" ||
		route.DollarSavings == nil || *route.DollarSavings != 0.0042 || route.CreditSavings == nil || *route.CreditSavings != 0.084 {
		t.Errorf("route %+v ok %v", route, ok)
	}
	if _, ok := Prism(fantasy.ResponseInfo{Header: http.Header{"Content-Type": {"text/event-stream"}}}); ok {
		t.Error("plain response reported a route")
	}
}

// TestErrors uses bodies Hyper returned live; the credit cases are the
// shapes a gateway uses when the account is out of money.
func TestErrors(t *testing.T) {
	tests := []struct {
		status int
		body   string
		kind   fantasy.ErrorKind
	}{
		{401, `{"error":{"message":"invalid token: token is malformed: token contains an invalid number of segments","type":"authentication_error","code":null}}`, fantasy.ErrAuth},
		{401, `{"error":{"message":"missing authorization","type":"authentication_error","code":null}}`, fantasy.ErrAuth},
		{404, `{"error":{"message":"model not found: no-such-model","type":"invalid_request_error","code":null}}`, fantasy.ErrNotFound},
		{400, `{"error":{"message":"request body is not valid JSON","type":"invalid_request_error","code":null}}`, fantasy.ErrInvalidRequest},
		{500, `{"error":{"message":"We’re sorry to report that something’s gone wrong.","type":"server_error","code":null}}`, fantasy.ErrTransient},
		{402, `{"error":{"message":"payment required","type":"invalid_request_error","code":null}}`, fantasy.ErrQuota},
		{403, `{"error":{"message":"Insufficient credits","type":"invalid_request_error","code":null}}`, fantasy.ErrQuota},
	}
	for _, tt := range tests {
		c := capture{status: tt.status, resp: tt.body}
		_, err := generate(t, &c, &fantasy.Request{})
		if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.Kind != tt.kind || fe.Status != tt.status || fe.Message == "" {
			t.Errorf("%d %s: %v", tt.status, tt.body, err)
		}
	}
}

// TestPrismSavingsFinite: savings are finite numbers; an unreadable
// trailer gives way to the header.
func TestPrismSavingsFinite(t *testing.T) {
	const name = HeaderDollarSavings
	for _, bad := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "Infinity", "1e999", "abc", ""} {
		info := fantasy.ResponseInfo{Trailer: http.Header{name: {bad}}}
		if r, ok := Prism(info); ok || r.DollarSavings != nil {
			t.Errorf("trailer %q read as %v", bad, *r.DollarSavings)
		}
		info = fantasy.ResponseInfo{Header: http.Header{name: {bad}}}
		if r, ok := Prism(info); ok || r.DollarSavings != nil {
			t.Errorf("header %q read as %v", bad, *r.DollarSavings)
		}
		info = fantasy.ResponseInfo{Header: http.Header{name: {"0.5"}}, Trailer: http.Header{name: {bad}}}
		if r, _ := Prism(info); r.DollarSavings == nil || *r.DollarSavings != 0.5 {
			t.Errorf("trailer %q hid the header: %v", bad, r.DollarSavings)
		}
	}
	info := fantasy.ResponseInfo{Header: http.Header{name: {"0.5"}}, Trailer: http.Header{name: {"0.75"}}}
	if r, _ := Prism(info); r.DollarSavings == nil || *r.DollarSavings != 0.75 {
		t.Errorf("trailer does not win: %v", r.DollarSavings)
	}
}
