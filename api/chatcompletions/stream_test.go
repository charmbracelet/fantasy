package chatcompletions

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

func sseBody(chunks ...string) string {
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString("data: " + c + "\n\n")
	}
	return b.String()
}

func collect(body string) (*fantasy.Response, []fantasy.Event, error) {
	var evs []fantasy.Event
	stream := Events(sse.NewReader(strings.NewReader(body)), "m", nil)
	resp, err := fantasy.Collect(func(yield func(fantasy.Event, error) bool) {
		for ev, err := range stream {
			if err == nil {
				evs = append(evs, ev)
			}
			if !yield(ev, err) {
				return
			}
		}
	})
	return resp, evs, err
}

type call struct{ id, name, input string }

func calls(r *fantasy.Response) []call {
	var out []call
	for _, c := range r.Message.ToolCalls() {
		out = append(out, call{c.ID, c.Name, string(c.Input)})
	}
	return out
}

// checkContract verifies the stream rules from model.go and the brief.
func checkContract(t *testing.T, evs []fantasy.Event) {
	t.Helper()
	if len(evs) == 0 || evs[0].Kind != fantasy.EventStart || evs[0].Info == nil {
		t.Fatalf("first event is not Start: %+v", evs)
	}
	open := map[int]bool{}
	next := 0 // the next PartEnd index
	for _, ev := range evs[1:] {
		switch ev.Kind {
		case fantasy.EventStart:
			t.Fatal("second Start")
		case fantasy.EventPartStart:
			if open[ev.Index] {
				t.Fatalf("part %d started twice", ev.Index)
			}
			open[ev.Index] = true
		case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
			if !open[ev.Index] {
				t.Fatalf("delta for closed part %d", ev.Index)
			}
		case fantasy.EventPartEnd:
			if ev.Index != next || !open[ev.Index] {
				t.Fatalf("PartEnd %d out of order (want %d)", ev.Index, next)
			}
			delete(open, ev.Index)
			next++
		}
	}
	if last := evs[len(evs)-1]; last.Kind == fantasy.EventFinish && len(open) > 0 {
		t.Fatalf("parts %v open at Finish", open)
	}
}

func TestStreamCases(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		text      string
		reasoning string
		calls     []call
		finish    fantasy.FinishReason
		usage     fantasy.Usage
		parts     []fantasy.PartKind
	}{
		{
			name: "text then usage chunk then trailing chunk",
			body: sseBody(`{"id":"c1","model":"m-1","choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"}}]}`,
				`{"id":"c1","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
				`{"id":"c1","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":4}}}`,
				`{"id":"c1","choices":[],"usage":null}`,
				`{"id":"c1","choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`,
				`[DONE]`),
			text: "Hello", finish: fantasy.FinishStop,
			usage: fantasy.Usage{InputTokens: 10, OutputTokens: 2, CacheReadTokens: 4},
			parts: []fantasy.PartKind{fantasy.PartText},
		},
		{
			name: "comments, blank data, missing delta, null fields, no DONE",
			body: ": OPENROUTER PROCESSING\n\ndata: \n\n" + sseBody(`{"id":"x","choices":[{"index":0}]}`,
				`{"id":"x","choices":[{"index":0,"delta":null,"finish_reason":null}]}`,
				`{"id":"x","choices":[{"index":0,"delta":{"content":null,"reasoning":null,"tool_calls":null}}]}`,
				`{"id":"x","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`),
			text: "ok", finish: fantasy.FinishStop, parts: []fantasy.PartKind{fantasy.PartText},
		},
		{
			name: "reasoning field variants, then text",
			body: sseBody(`{"choices":[{"delta":{"reasoning_content":"a"}}]}`,
				`{"choices":[{"delta":{"reasoning":"b"}}]}`,
				`{"choices":[{"delta":{"reasoning_text":"c"}}]}`,
				`{"choices":[{"delta":{"reasoning_content":"d","content":"T"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`),
			reasoning: "abcd", text: "T", finish: fantasy.FinishStop,
			parts: []fantasy.PartKind{fantasy.PartReasoning, fantasy.PartText},
		},
		{
			name: "text and tool fragment in one delta, concatenated args",
			body: sseBody(`{"choices":[{"delta":{"content":"Let me","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":"{\"a\":"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_b","function":{"name":"mul","arguments":""}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`),
			text: "Let me", finish: fantasy.FinishToolCalls,
			calls: []call{{"call_a", "add", `{"a":1}`}, {"call_b", "mul", `{}`}},
			parts: []fantasy.PartKind{fantasy.PartText, fantasy.PartToolCall, fantasy.PartToolCall},
		},
		{
			name: "unindexed parallel calls (Gemini) with finish stop",
			body: sseBody(`{"choices":[{"delta":{"tool_calls":[{"id":"g1","type":"function","function":{"name":"w","arguments":"{\"city\":\"Paris\"}"}}]},"index":0}],"usage":{"prompt_tokens":106,"completion_tokens":16,"total_tokens":163}}`,
				`{"choices":[{"delta":{"tool_calls":[{"id":"g2","type":"function","function":{"name":"w","arguments":"{\"city\":\"Tokyo\"}"}}]},"index":0}],"usage":{"prompt_tokens":106,"completion_tokens":32,"total_tokens":179}}`,
				`{"choices":[{"delta":{"tool_calls":[{"id":"g1","function":{"arguments":""}}]},"index":0}]}`,
				`{"choices":[{"delta":{"role":"assistant"},"finish_reason":"stop","index":0}],"usage":{"prompt_tokens":106,"completion_tokens":55,"total_tokens":202}}`),
			finish: fantasy.FinishToolCalls,
			calls:  []call{{"g1", "w", `{"city":"Paris"}`}, {"g2", "w", `{"city":"Tokyo"}`}},
			usage:  fantasy.Usage{InputTokens: 106, OutputTokens: 55},
			parts:  []fantasy.PartKind{fantasy.PartToolCall, fantasy.PartToolCall},
		},
		{
			name: "unindexed nameless fragments continue the latest call",
			body: sseBody(`{"choices":[{"delta":{"tool_calls":[{"function":{"name":"a","arguments":"{\"x\""}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":":1}"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"function":{"name":"b","arguments":"{}"}},{"function":{"name":"c"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`),
			finish: fantasy.FinishToolCalls,
			calls:  []call{{"tool-call-0", "a", `{"x":1}`}, {"tool-call-1", "b", `{}`}, {"tool-call-2", "c", `{}`}},
			parts:  []fantasy.PartKind{fantasy.PartToolCall, fantasy.PartToolCall, fantasy.PartToolCall},
		},
		{
			name:   "no finish_reason but every call parses is a tool-call turn",
			body:   sseBody(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"q","function":{"name":"a","arguments":"{}"}}]}}]}`),
			finish: fantasy.FinishToolCalls,
			calls:  []call{{"q", "a", `{}`}},
			parts:  []fantasy.PartKind{fantasy.PartToolCall},
		},
		{
			name: "empty opener waits for a name, text after a tool call",
			body: sseBody(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"k","type":"function","function":{}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"n","arguments":{"obj":true}}}]}}]}`,
				`{"choices":[{"delta":{"content":"after"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`),
			text: "after", finish: fantasy.FinishToolCalls,
			calls: []call{{"k", "n", `{"obj":true}`}},
			parts: []fantasy.PartKind{fantasy.PartToolCall, fantasy.PartText},
		},
		{
			name: "truncated by length keeps invalid args as a JSON string",
			body: sseBody(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"t","function":{"name":"n","arguments":"{\"a\":"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"length"}]}`),
			finish: fantasy.FinishLength,
			calls:  []call{{"t", "n", `"{\"a\":"`}},
			parts:  []fantasy.PartKind{fantasy.PartToolCall},
		},
		{
			name: "xAI disjoint reasoning tokens are folded into output",
			body: sseBody(`{"choices":[{"delta":{"content":"x"},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":288,"completion_tokens":27,"total_tokens":628,"prompt_tokens_details":{"cached_tokens":287},"completion_tokens_details":{"reasoning_tokens":313}}}`),
			text: "x", finish: fantasy.FinishStop,
			usage: fantasy.Usage{InputTokens: 288, CacheReadTokens: 287, OutputTokens: 340, ReasoningTokens: 313},
			parts: []fantasy.PartKind{fantasy.PartText},
		},
		{
			name: "other choices are ignored, array content is joined",
			body: sseBody(`{"choices":[{"index":1,"delta":{"content":"no"}},{"index":0,"delta":{"content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}}]}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":"content_filter"}]}`),
			text: "ab", finish: fantasy.FinishContentFilter, parts: []fantasy.PartKind{fantasy.PartText},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, evs, err := collect(tt.body)
			if err != nil {
				t.Fatal(err)
			}
			checkContract(t, evs)
			var reasoning string
			var kinds []fantasy.PartKind
			for _, p := range resp.Message.Parts {
				kinds = append(kinds, p.Kind)
				if p.Kind == fantasy.PartReasoning {
					reasoning += p.Reasoning.Text
					if p.Reasoning.Producer != "chatcompletions:m" {
						t.Errorf("producer %q", p.Reasoning.Producer)
					}
				}
			}
			if got := resp.Text(); got != tt.text {
				t.Errorf("text %q, want %q", got, tt.text)
			}
			if reasoning != tt.reasoning {
				t.Errorf("reasoning %q, want %q", reasoning, tt.reasoning)
			}
			if got := calls(resp); !equalCalls(got, tt.calls) {
				t.Errorf("calls %v, want %v", got, tt.calls)
			}
			if resp.Finish != tt.finish {
				t.Errorf("finish %v, want %v", resp.Finish, tt.finish)
			}
			if resp.Usage != tt.usage {
				t.Errorf("usage %+v, want %+v", resp.Usage, tt.usage)
			}
			if !equalKinds(kinds, tt.parts) {
				t.Errorf("parts %v, want %v", kinds, tt.parts)
			}
		})
	}
}

func equalCalls(a, b []call) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalKinds(a, b []fantasy.PartKind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestStreamErrors(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		kind      fantasy.ErrorKind
		code      string
		first     bool // the error is the first item
		textSoFar string
	}{
		{"error object first", sseBody(`{"error":{"message":"slow down","type":"requests","code":"rate_limit_exceeded"}}`), fantasy.ErrRateLimit, "rate_limit_exceeded", true, ""},
		{"error mid-stream with numeric code", sseBody(`{"id":"a","choices":[{"delta":{"content":"hi"}}]}`, `{"id":"a","error":{"message":"upstream","code":502},"choices":[{"delta":{},"finish_reason":"error"}]}`), fantasy.ErrTransient, "502", false, ""},
		{"error event", "event: error\ndata: {\"error\":{\"message\":\"too long\",\"code\":\"context_length_exceeded\"}}\n\n", fantasy.ErrContextOverflow, "context_length_exceeded", true, ""},
		{"no finish reason", sseBody(`{"choices":[{"delta":{"content":"cut"}}]}`), fantasy.ErrTransient, "", false, "cut"},
		{"no finish, partial tool args", sseBody(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"n","arguments":"{"}}]}}]}`), fantasy.ErrTransient, "", false, ""},
		{"empty stream", "data: [DONE]\n\n", fantasy.ErrTransient, "", true, ""},
		{"malformed chunk", sseBody(`{"choices":[`), fantasy.ErrUnknown, "", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var first error
			n := 0
			for ev, err := range Events(sse.NewReader(strings.NewReader(tt.body)), "m", nil) {
				if err != nil {
					first = err
					if tt.first && (n != 0 || ev != (fantasy.Event{})) {
						t.Errorf("error is item %d with event %+v", n, ev)
					}
					break
				}
				n++
			}
			fe, ok := errors.AsType[*fantasy.Error](first)
			if !ok {
				t.Fatalf("got %T %v", first, first)
			}
			if fe.Kind != tt.kind || fe.Code != tt.code || fe.API != API {
				t.Errorf("got kind %v code %q api %q, want %v %q", fe.Kind, fe.Code, fe.API, tt.kind, tt.code)
			}
			resp, _, _ := collect(tt.body)
			if resp.Text() != tt.textSoFar {
				t.Errorf("parts so far %q, want %q", resp.Text(), tt.textSoFar)
			}
		})
	}
}

type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error { c.closed = true; return nil }

type fixedRT struct {
	status int
	header http.Header
	body   string
	sent   *http.Request
	rc     *closeTracker
}

func (f *fixedRT) RoundTrip(r *http.Request) (*http.Response, error) {
	f.sent = r
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	f.rc = &closeTracker{Reader: strings.NewReader(f.body)}
	h := f.header
	if h == nil {
		h = http.Header{"Content-Type": {"text/event-stream"}}
	}
	return &http.Response{StatusCode: f.status, Header: h, Body: f.rc, Request: r}, nil
}

func TestClientHTTPErrors(t *testing.T) {
	tests := []struct {
		status int
		body   string
		kind   fantasy.ErrorKind
		code   string
		param  string
		msg    string
	}{
		{400, `{"error":{"message":"This model's maximum context length is 128000 tokens.","type":"invalid_request_error","code":"context_length_exceeded","param":"messages"}}`, fantasy.ErrContextOverflow, "context_length_exceeded", "messages", "This model's maximum context length is 128000 tokens."},
		{429, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota","param":null}}`, fantasy.ErrQuota, "insufficient_quota", "", "You exceeded your current quota"},
		{429, `{"error":{"message":"Rate limit","type":"tokens","code":"rate_limit_exceeded"}}`, fantasy.ErrRateLimit, "rate_limit_exceeded", "", "Rate limit"},
		{401, `{"error":{"message":"Incorrect API key","type":"invalid_request_error","code":"invalid_api_key"}}`, fantasy.ErrAuth, "invalid_api_key", "", "Incorrect API key"},
		{400, `{"error":{"message":"blocked","type":"invalid_request_error","code":"content_filter","param":"prompt"}}`, fantasy.ErrContentFilter, "content_filter", "prompt", "blocked"},
		{400, `{"error":{"message":"Unrecognized request argument supplied: foo","type":"invalid_request_error","param":"foo","code":null}}`, fantasy.ErrInvalidRequest, "invalid_request_error", "foo", "Unrecognized request argument supplied: foo"},
		{400, `{"error":"The prompt is too long: 200000, model maximum context length: 131072"}`, fantasy.ErrContextOverflow, "", "", "The prompt is too long: 200000, model maximum context length: 131072"},
		{400, `[{"error":{"code":400,"message":"bad schema","status":"INVALID_ARGUMENT"}}]`, fantasy.ErrInvalidRequest, "400", "", "bad schema"},
		{502, `<html>bad gateway</html>`, fantasy.ErrTransient, "", "", "<html>bad gateway</html>"},
		{404, `{"message":"model not found","type":"not_found_error"}`, fantasy.ErrNotFound, "not_found_error", "", "model not found"},
	}
	for _, tt := range tests {
		rt := &fixedRT{status: tt.status, body: tt.body, header: http.Header{"X-Request-Id": {"req_9"}}}
		c := &Client{Client: transport.Client{BaseURL: "http://x/v1", HTTP: &http.Client{Transport: rt}}}
		_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}})
		fe, ok := errors.AsType[*fantasy.Error](err)
		if !ok {
			t.Fatalf("%d: got %T %v", tt.status, err, err)
		}
		if fe.Kind != tt.kind || fe.Code != tt.code || fe.Param != tt.param || fe.Message != tt.msg || fe.Status != tt.status || fe.RequestID != "req_9" {
			t.Errorf("%s:\n got %v code=%q param=%q msg=%q status=%d rid=%q", tt.body, fe.Kind, fe.Code, fe.Param, fe.Message, fe.Status, fe.RequestID)
		}
	}
}

func TestClientRequest(t *testing.T) {
	var got []byte
	var path, accept, custom string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		path, accept, custom = r.URL.Path, r.Header.Get("Accept"), r.Header.Get("X-Custom")
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Trailer", "X-Trail")
		io.WriteString(w, sseBody(`{"id":"r","model":"served","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`, "[DONE]"))
		w.Header().Set("X-Trail", "t")
	}))
	defer srv.Close()
	c := &Client{
		Client: transport.Client{BaseURL: srv.URL + "/v1", HTTP: srv.Client(), Auth: transport.Bearer("k")},
		Adapter: Adapter{Prepare: func(_ context.Context, r *Request) (string, error) {
			r.User = "u1"
			return "/v1/custom/chat", nil
		}},
	}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi <b>&</b>")}, Headers: http.Header{"X-Custom": {"1"}},
		Extra: map[string]jsontext.Value{"seed": jsontext.Value("7")}}
	resp, err := fantasy.Generate(t.Context(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/v1/custom/chat" || accept != "text/event-stream" || custom != "1" {
		t.Errorf("path %q accept %q custom %q", path, accept, custom)
	}
	want := `{"model":"m","messages":[{"role":"user","content":"hi <b>&</b>"}],"stream":true,"stream_options":{"include_usage":true},"user":"u1","seed":7}`
	if strings.TrimSpace(string(got)) != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
	if resp.Text() != "ok" || resp.Info.Model != "served" || resp.Info.ID != "r" || resp.Info.Header.Get("Content-Type") == "" {
		t.Errorf("resp %+v", resp)
	}
	if resp.Info.Trailer.Get("X-Trail") != "t" {
		t.Errorf("trailer %v", resp.Info.Trailer)
	}
}

func TestClientBreakClosesBody(t *testing.T) {
	rt := &fixedRT{status: 200, body: sseBody(`{"choices":[{"delta":{"content":"a"}}]}`, `{"choices":[{"delta":{"content":"b"}}]}`)}
	c := &Client{Client: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: rt}}}
	for ev := range c.Stream(t.Context(), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if ev.Kind == fantasy.EventTextDelta {
			break
		}
	}
	if !rt.rc.closed {
		t.Fatal("body not closed after break")
	}
}

func TestClientConvertErrorFirst(t *testing.T) {
	c := &Client{}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.FilePart("application/zip", []byte("x"))}}}}
	for ev, err := range c.Stream(t.Context(), req) {
		if fantasy.KindOf(err) != fantasy.ErrInvalidRequest || ev != (fantasy.Event{}) {
			t.Fatalf("got %+v %v", ev, err)
		}
		break
	}
}
