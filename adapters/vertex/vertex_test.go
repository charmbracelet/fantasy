package vertex_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/vertex"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
)

// fake answers every request with one response and keeps the last request.
type fake struct {
	status int
	ctype  string
	body   string
	req    *http.Request
	sent   []byte
	n      int
}

func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	f.n++
	f.req = r
	f.sent, _ = io.ReadAll(r.Body)
	r.Body.Close()
	ct := f.ctype
	if ct == "" {
		ct = "text/event-stream"
	}
	return &http.Response{StatusCode: f.status, Header: http.Header{"Content-Type": {ct}},
		Body: io.NopCloser(strings.NewReader(f.body)), Request: r}, nil
}

const geminiOK = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"modelVersion\":\"g\"}\r\n\r\n"

const claudeOK = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"c\",\"usage\":{\"input_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

func TestBaseURL(t *testing.T) {
	for loc, want := range map[string]string{
		"us-east5":     "https://us-east5-aiplatform.googleapis.com",
		"europe-west4": "https://europe-west4-aiplatform.googleapis.com",
		"global":       "https://aiplatform.googleapis.com",
		"":             "https://aiplatform.googleapis.com",
		"us":           "https://aiplatform.us.rep.googleapis.com",
		"eu":           "https://aiplatform.eu.rep.googleapis.com",
	} {
		if got := vertex.BaseURL(loc); got != want {
			t.Errorf("BaseURL(%q) = %s, want %s", loc, got, want)
		}
	}
	// A location that is not a location name must not become part of the
	// host or URL: before, BaseURL("evil.com/") returned
	// https://evil.com/-aiplatform.googleapis.com.
	for _, loc := range []string{
		"evil.com/", "us-east-1?x=", "us-east-1#x", "us-east-1%2F", "us-east-1\\x",
		"-us-east5", "us-east5-", "US-EAST5", "us east5", "us_east5", "us-east5\n",
	} {
		if got := vertex.BaseURL(loc); got != "" {
			t.Errorf("BaseURL(%q) = %q, want \"\"", loc, got)
		}
	}
}

// history has a tool call and its result, both with ids.
func history() []fantasy.Message {
	return []fantasy.Message{
		fantasy.User("weather?"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "call_1", Name: "weather", Input: jsontext.Value(`{"city":"Paris"}`)})}},
		{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: "call_1", Name: "weather", Parts: []fantasy.Part{fantasy.TextPart("40 C")}})}},
	}
}

func TestGeminiRequest(t *testing.T) {
	for _, tc := range []struct {
		location, model, url string
		ids                  bool // Gemini 3 and later keep call ids
	}{
		{"us-east5", "gemini-2.5-flash", "https://us-east5-aiplatform.googleapis.com/v1beta1/projects/p/locations/us-east5/publishers/google/models/gemini-2.5-flash:streamGenerateContent?alt=sse", false},
		{"global", "gemini-3.1-flash-lite", "https://aiplatform.googleapis.com/v1beta1/projects/p/locations/global/publishers/google/models/gemini-3.1-flash-lite:streamGenerateContent?alt=sse", true},
		{"us", "publishers/google/models/gemini-3-pro", "https://aiplatform.us.rep.googleapis.com/v1beta1/projects/p/locations/us/publishers/google/models/gemini-3-pro:streamGenerateContent?alt=sse", true},
		{"us-central1", "projects/q/locations/us-central1/endpoints/123", "https://us-central1-aiplatform.googleapis.com/v1beta1/projects/q/locations/us-central1/endpoints/123:streamGenerateContent?alt=sse", false},
	} {
		f := &fake{status: 200, body: geminiOK}
		c := vertex.NewGenerateContent("p", tc.location, static("tok"))
		c.Transport.HTTP = &http.Client{Transport: f}
		req := fantasy.Request{Model: tc.model, Messages: history(),
			Options: []fantasy.Option{&generatecontent.Options{Extra: map[string]jsontext.Value{"labels": jsontext.Value(`{"team":"x"}`)}}}}
		r, err := fantasy.Generate(t.Context(), c, &req)
		if err != nil {
			t.Fatal(err)
		}
		if r.Text() != "ok" {
			t.Errorf("text %q", r.Text())
		}
		if f.req.URL.String() != tc.url {
			t.Errorf("url %s\nwant %s", f.req.URL, tc.url)
		}
		if h := f.req.Header; h.Get("Authorization") != "Bearer tok" || h.Get("X-Goog-Api-Key") != "" {
			t.Errorf("headers %v", h)
		}
		var body struct {
			Contents []struct {
				Parts []map[string]jsontext.Value `json:"parts"`
			} `json:"contents"`
			Labels map[string]string `json:"labels"`
		}
		if err := json.Unmarshal(f.sent, &body); err != nil {
			t.Fatalf("%v: %s", err, f.sent)
		}
		call, res := `{"name":"weather","args":{"city":"Paris"}}`, `{"name":"weather","response":{"output":"40 C"}}`
		if tc.ids {
			call, res = `{"id":"call_1",`+call[1:], `{"id":"call_1",`+res[1:]
		}
		if len(body.Contents) != 3 || body.Labels["team"] != "x" ||
			string(body.Contents[1].Parts[0]["functionCall"]) != call ||
			string(body.Contents[2].Parts[0]["functionResponse"]) != res {
			t.Errorf("%s body %s", tc.model, f.sent)
		}
	}
}

func TestAnthropicRequest(t *testing.T) {
	f := &fake{status: 200, body: claudeOK}
	c := vertex.NewMessages("p", "us-east5", static("tok"))
	c.Transport.HTTP = &http.Client{Transport: f}
	extra := map[string]jsontext.Value{"metadata": jsontext.Value(`{"user_id":"u"}`)}
	req := fantasy.Request{Model: "claude-sonnet-4-5@20250929", MaxTokens: 10, Messages: history(),
		Options: []fantasy.Option{&messages.Options{Betas: []string{"context-1m-2025-08-07"}, Extra: extra}}}
	r, err := fantasy.Generate(t.Context(), c, &req)
	if err != nil {
		t.Fatal(err)
	}
	if r.Text() != "ok" {
		t.Errorf("text %q", r.Text())
	}
	const url = "https://us-east5-aiplatform.googleapis.com/v1/projects/p/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-5@20250929:streamRawPredict"
	if f.req.URL.String() != url {
		t.Errorf("url %s", f.req.URL)
	}
	h := f.req.Header
	if h.Get("Authorization") != "Bearer tok" || h.Get("X-Api-Key") != "" || h.Get("Anthropic-Beta") != "context-1m-2025-08-07" {
		t.Errorf("headers %v", h)
	}
	var body map[string]any
	if err := json.Unmarshal(f.sent, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["model"]; ok || body["anthropic_version"] != "vertex-2023-10-16" || body["stream"] != true || body["metadata"] == nil {
		t.Errorf("body %s", f.sent)
	}
	if len(extra) != 1 {
		t.Errorf("caller's Extra changed: %v", extra)
	}

	// model never reaches the body, from Extra either.
	extra = map[string]jsontext.Value{"model": jsontext.Value(`"claude-x"`)}
	req.SetOption(&messages.Options{Extra: extra})
	if _, err := fantasy.Generate(t.Context(), c, &req); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(f.sent, []byte(`"model"`)) || !bytes.Contains(f.sent, []byte(`"anthropic_version":"vertex-2023-10-16"`)) {
		t.Errorf("body %s", f.sent)
	}
	if len(extra) != 1 || string(extra["model"]) != `"claude-x"` {
		t.Errorf("caller's Extra changed: %v", extra)
	}

	// A caller's anthropic_version wins.
	req.SetOption(&messages.Options{Extra: map[string]jsontext.Value{"anthropic_version": jsontext.Value(`"vertex-2099-01-01"`)}})
	if _, err := fantasy.Generate(t.Context(), c, &req); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(f.sent, []byte(`"anthropic_version":"vertex-2099-01-01"`)) || bytes.Count(f.sent, []byte("anthropic_version")) != 1 {
		t.Errorf("body %s", f.sent)
	}
}

// TestExpress checks express mode: global host, no project, the key in
// x-goog-api-key and nowhere else.
func TestExpress(t *testing.T) {
	const base = "https://aiplatform.googleapis.com/v1beta1/"
	for _, tc := range []struct{ model, cache, url, sentCache string }{
		{"gemini-2.5-flash-lite", "c", base + "publishers/google/models/gemini-2.5-flash-lite:streamGenerateContent?alt=sse", "cachedContents/c"},
		{"models/gemini-3-flash", "cachedContents/c", base + "models/gemini-3-flash:streamGenerateContent?alt=sse", "cachedContents/c"},
		{"google/gemini-3-flash", "", base + "publishers/google/models/gemini-3-flash:streamGenerateContent?alt=sse", ""},
		{"projects/q/locations/l/endpoints/1", "projects/q/locations/l/cachedContents/c", base + "projects/q/locations/l/endpoints/1:streamGenerateContent?alt=sse", "projects/q/locations/l/cachedContents/c"},
	} {
		f := &fake{status: 200, body: geminiOK}
		c := vertex.NewGenerateContentExpress("k3y")
		c.Transport.HTTP = &http.Client{Transport: f}
		req := fantasy.Request{Model: tc.model, Messages: history(), Options: []fantasy.Option{&generatecontent.Options{CachedContent: tc.cache}}}
		if _, err := fantasy.Generate(t.Context(), c, &req); err != nil {
			t.Fatal(err)
		}
		if f.req.URL.String() != tc.url {
			t.Errorf("url %s\nwant %s", f.req.URL, tc.url)
		}
		if h := f.req.Header; h.Get("X-Goog-Api-Key") != "k3y" || h.Get("Authorization") != "" || strings.Contains(f.req.URL.RawQuery, "k3y") {
			t.Errorf("headers %v", h)
		}
		var body struct {
			CachedContent string `json:"cachedContent"`
		}
		ids := !strings.Contains(tc.model, "endpoints") && !strings.Contains(tc.model, "2.5")
		if err := json.Unmarshal(f.sent, &body); err != nil || body.CachedContent != tc.sentCache || bytes.Contains(f.sent, []byte(`"id"`)) != ids {
			t.Errorf("body %s", f.sent)
		}
	}
}

// TestModelNames checks model ids resolve as genai's tModelFullName does.
func TestModelNames(t *testing.T) {
	const pre = "/projects/p/locations/us-east5/"
	for _, tc := range []struct{ model, gemini, claude string }{
		{"gemini-2.5-flash", pre + "publishers/google/models/gemini-2.5-flash", pre + "publishers/anthropic/models/gemini-2.5-flash"},
		{"models/gemini-2.5-flash", pre + "publishers/google/models/gemini-2.5-flash", pre + "publishers/anthropic/models/gemini-2.5-flash"},
		{"google/gemini-2.5-flash", pre + "publishers/google/models/gemini-2.5-flash", pre + "publishers/google/models/gemini-2.5-flash"},
		{"anthropic/claude-sonnet-4-5@20250929", pre + "publishers/anthropic/models/claude-sonnet-4-5@20250929", pre + "publishers/anthropic/models/claude-sonnet-4-5@20250929"},
		{"publishers/google/models/gemini-3-pro", pre + "publishers/google/models/gemini-3-pro", pre + "publishers/google/models/gemini-3-pro"},
		{"projects/q/locations/l/endpoints/123", "/projects/q/locations/l/endpoints/123", "/projects/q/locations/l/endpoints/123"},
	} {
		g := &fake{status: 200, body: geminiOK}
		gc := vertex.NewGenerateContent("p", "us-east5", static("tok"))
		gc.Transport.HTTP = &http.Client{Transport: g}
		a := &fake{status: 200, body: claudeOK}
		ac := vertex.NewMessages("p", "us-east5", static("tok"))
		ac.Transport.HTTP = &http.Client{Transport: a}
		req := fantasy.Request{Model: tc.model, MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}
		if _, err := fantasy.Generate(t.Context(), gc, &req); err != nil {
			t.Fatal(err)
		}
		if _, err := fantasy.Generate(t.Context(), ac, &req); err != nil {
			t.Fatal(err)
		}
		if got, want := g.req.URL.Path, "/v1beta1"+tc.gemini+":streamGenerateContent"; got != want {
			t.Errorf("gemini %s: %s, want %s", tc.model, got, want)
		}
		if got, want := a.req.URL.Path, "/v1"+tc.claude+":streamRawPredict"; got != want {
			t.Errorf("claude %s: %s, want %s", tc.model, got, want)
		}
	}
}

// TestCachedContent checks cache names expand as genai's tResourceName
// does on Vertex.
func TestCachedContent(t *testing.T) {
	const full = "projects/p/locations/us-east5/cachedContents/c"
	for name, want := range map[string]string{
		"cachedContents/c":                    full,
		"c":                                   full,
		"locations/us-east5/cachedContents/c": "projects/p/locations/us-east5/cachedContents/c",
		"projects/q/locations/eu/cachedContents/c": "projects/q/locations/eu/cachedContents/c",
		"a/b/c": "a/b/c",
	} {
		f := &fake{status: 200, body: geminiOK}
		c := vertex.NewGenerateContent("p", "us-east5", static("tok"))
		c.Transport.HTTP = &http.Client{Transport: f}
		opts := &generatecontent.Options{CachedContent: name}
		req := fantasy.Request{Model: "g", Messages: []fantasy.Message{fantasy.User("hi")}, Options: []fantasy.Option{opts}}
		if _, err := fantasy.Generate(t.Context(), c, &req); err != nil {
			t.Fatal(err)
		}
		var body struct {
			CachedContent string `json:"cachedContent"`
		}
		if err := json.Unmarshal(f.sent, &body); err != nil || body.CachedContent != want {
			t.Errorf("%s: sent %s, want %s (%v)", name, body.CachedContent, want, err)
		}
		if opts.CachedContent != name {
			t.Errorf("caller's option changed to %s", opts.CachedContent)
		}
	}
}

func TestPrepareErrors(t *testing.T) {
	boom := errors.New("no credentials")
	for _, tc := range []struct {
		name, project, location, model string
		auth                           vertex.TokenFunc
		kind                           fantasy.ErrorKind
		param                          string
	}{
		{"no model", "p", "", "", nil, fantasy.ErrInvalidRequest, "model"},
		{"query in model", "p", "", "gemini?alt=json", nil, fantasy.ErrInvalidRequest, "model"},
		{"ampersand in model", "p", "", "gemini&x=1", nil, fantasy.ErrInvalidRequest, "model"},
		{"dot dot", "p", "", "../../x", nil, fantasy.ErrInvalidRequest, "model"},
		{"no project", "", "", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "project"},
		{"token error", "p", "", "gemini-2.5-flash", func(context.Context) (string, error) { return "", boom }, fantasy.ErrAuth, ""},
		// A project must be one path segment: before, "p/../q" built a
		// path to another project's resource and "p?x=" changed the URL.
		{"project dot dot", "p/../q", "", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "project"},
		{"project slash", "p/q", "", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "project"},
		{"project backslash", "p\\q", "", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "project"},
		{"project query", "p?x=1", "", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "project"},
		{"project fragment", "p#x", "", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "project"},
		{"project percent", "p%2Fq", "", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "project"},
		{"project control", "p\x00q", "", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "project"},
		{"project space", "p q", "", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "project"},
		{"project with resource model", "p/../q", "", "projects/q/locations/l/endpoints/1", nil, fantasy.ErrInvalidRequest, "project"},
		// A location must be a location name.
		{"location slash", "p", "evil.com/", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "location"},
		{"location query", "p", "us-east-1?x=", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "location"},
		{"location dot dot", "p", "../x", "gemini-2.5-flash", nil, fantasy.ErrInvalidRequest, "location"},
		{"location with resource model", "p", "evil.com/", "projects/q/locations/l/endpoints/1", nil, fantasy.ErrInvalidRequest, "location"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			location := tc.location
			if location == "" {
				location = "us-east5"
			}
			f := &fake{status: 200, body: geminiOK}
			g := vertex.NewGenerateContent(tc.project, location, vertex.TokenAuth(tc.auth))
			g.Transport.HTTP = &http.Client{Transport: f}
			a := vertex.NewMessages(tc.project, location, vertex.TokenAuth(tc.auth))
			a.Transport.HTTP = &http.Client{Transport: f}
			for _, m := range []fantasy.Model{g, a} {
				_, err := fantasy.Generate(t.Context(), m, &fantasy.Request{Model: tc.model, MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}})
				fe, ok := errors.AsType[*fantasy.Error](err)
				if !ok || fe.Kind != tc.kind || fe.Param != tc.param {
					t.Errorf("%T: %#v", m, err)
				}
				if tc.kind == fantasy.ErrAuth && !errors.Is(err, boom) {
					t.Errorf("cause lost: %v", err)
				}
			}
			if f.n != 0 {
				t.Errorf("sent %d requests", f.n)
			}
		})
	}
}

// TestErrors checks Vertex error bodies go through the APIs' own
// classifiers: google.rpc.Status for both, Anthropic's for Claude.
func TestErrors(t *testing.T) {
	const quota = `{"error":{"code":429,"message":"Quota exceeded for aiplatform.googleapis.com/generate_content_requests_per_minute_per_project_per_base_model.","status":"RESOURCE_EXHAUSTED"}}`
	const denied = `{"error":{"code":403,"message":"Permission 'aiplatform.endpoints.predict' denied on resource.","status":"PERMISSION_DENIED"}}`
	const missing = `{"error":{"code":404,"message":"Publisher Model ` + "`x`" + ` was not found.","status":"NOT_FOUND"}}`
	// Recorded live from streamRawPredict: Vertex wraps its own errors in an array.
	const noAccess = "[{\n  \"error\": {\n    \"code\": 404,\n    \"message\": \"Publisher model `projects/p/locations/us-east5/publishers/anthropic/models/claude-haiku-4-5@20251001` was not found or your project does not have access to it.\",\n    \"status\": \"NOT_FOUND\"\n  }\n}\n]"
	const badToken = "[{\n  \"error\": {\n    \"code\": 401,\n    \"message\": \"Request had invalid authentication credentials.\",\n    \"status\": \"UNAUTHENTICATED\",\n    \"details\": [{\"@type\": \"type.googleapis.com/google.rpc.ErrorInfo\", \"reason\": \"CREDENTIALS_MISSING\"}]\n  }\n}\n]"
	const overloaded = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	const long = `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`
	for _, tc := range []struct {
		name   string
		claude bool
		status int
		body   string
		api    string
		kind   fantasy.ErrorKind
	}{
		{"gemini quota", false, 429, quota, generatecontent.API, fantasy.ErrRateLimit},
		{"gemini denied", false, 403, denied, generatecontent.API, fantasy.ErrAuth},
		{"gemini not found", false, 404, missing, generatecontent.API, fantasy.ErrNotFound},
		{"claude quota", true, 429, quota, messages.API, fantasy.ErrRateLimit},
		{"claude denied", true, 403, denied, messages.API, fantasy.ErrAuth},
		{"claude not found", true, 404, missing, messages.API, fantasy.ErrNotFound},
		{"claude no access", true, 404, noAccess, messages.API, fantasy.ErrNotFound},
		{"claude bad token", true, 401, badToken, messages.API, fantasy.ErrAuth},
		{"claude overloaded", true, 529, overloaded, messages.API, fantasy.ErrOverloaded},
		{"claude too long", true, 400, long, messages.API, fantasy.ErrContextOverflow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{status: tc.status, ctype: "application/json", body: tc.body}
			var m fantasy.Model
			if tc.claude {
				c := vertex.NewMessages("p", "us-east5", static("tok"))
				c.Transport.HTTP = &http.Client{Transport: f}
				m = c
			} else {
				c := vertex.NewGenerateContent("p", "us-east5", static("tok"))
				c.Transport.HTTP = &http.Client{Transport: f}
				m = c
			}
			_, err := fantasy.Generate(t.Context(), m, &fantasy.Request{Model: "x", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}})
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok || fe.Kind != tc.kind || fe.API != tc.api || fe.Status != tc.status || fe.Message == "" || fe.Message == http.StatusText(tc.status) {
				t.Errorf("%#v", err)
			}
		})
	}
}

// TestNoProject: NewGenerateContent("", "", auth) no longer means express
// mode, which is NewGenerateContentExpress's job: both constructors
// require a project and fail the request before sending it, for a model
// that is not itself a full resource name.
func TestNoProject(t *testing.T) {
	for _, location := range []string{"", "us-east5"} {
		g := &fake{status: 200, body: geminiOK}
		gc := vertex.NewGenerateContent("", location, static("tok"))
		gc.Transport.HTTP = &http.Client{Transport: g}
		a := &fake{status: 200, body: claudeOK}
		ac := vertex.NewMessages("", location, static("tok"))
		ac.Transport.HTTP = &http.Client{Transport: a}
		for _, m := range []fantasy.Model{gc, ac} {
			_, err := fantasy.Generate(t.Context(), m, &fantasy.Request{Model: "gemini-2.5-flash", MaxTokens: 1, Messages: history()})
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != "project" {
				t.Errorf("%T location %q: %#v", m, location, err)
			}
		}
		if g.n != 0 || a.n != 0 {
			t.Errorf("location %q: sent %d and %d requests", location, g.n, a.n)
		}
	}
}

// TestResourceModelWithoutProject: a model id that already names a
// projects/... resource is sent as is with no project, on both APIs; the
// docs' "project is required" holds only for the other model ids.
func TestResourceModelWithoutProject(t *testing.T) {
	g := &fake{status: 200, body: geminiOK}
	gc := vertex.NewGenerateContent("", "us-east5", static("tok"))
	gc.Transport.HTTP = &http.Client{Transport: g}
	a := &fake{status: 200, body: claudeOK}
	ac := vertex.NewMessages("", "us-east5", static("tok"))
	ac.Transport.HTTP = &http.Client{Transport: a}
	req := &fantasy.Request{Model: "projects/q/locations/l/endpoints/1", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}
	if _, err := fantasy.Generate(t.Context(), gc, req); err != nil {
		t.Fatal(err)
	}
	if _, err := fantasy.Generate(t.Context(), ac, req); err != nil {
		t.Fatal(err)
	}
	if got, want := g.req.URL.Path, "/v1beta1/projects/q/locations/l/endpoints/1:streamGenerateContent"; got != want {
		t.Errorf("gemini path %s, want %s", got, want)
	}
	if got, want := a.req.URL.Path, "/v1/projects/q/locations/l/endpoints/1:streamRawPredict"; got != want {
		t.Errorf("claude path %s, want %s", got, want)
	}
}

// TestExpressNoKey: an empty express key sends no x-goog-api-key header at
// all; before, it sent an empty one.
func TestExpressNoKey(t *testing.T) {
	f := &fake{status: 200, body: geminiOK}
	c := vertex.NewGenerateContentExpress("")
	c.Transport.HTTP = &http.Client{Transport: f}
	req := &fantasy.Request{Model: "gemini-2.5-flash", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.req.Header["X-Goog-Api-Key"]; ok || f.req.Header.Get("Authorization") != "" {
		t.Errorf("headers %v", f.req.Header)
	}
}
