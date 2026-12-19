package responses

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

func sseBody(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString("data: " + e + "\n\n")
	}
	return b.String()
}

const (
	evCreated   = `{"type":"response.created","response":{"id":"resp_1","model":"m-2025","status":"in_progress","output":[]}}`
	evCompleted = `{"type":"response.completed","response":{"id":"resp_1","model":"m-2025","status":"completed","usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":4},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":3}}}}`
)

// run decodes body and collects the events and the error.
func run(t *testing.T, body string) (*fantasy.Response, []fantasy.Event, error) {
	t.Helper()
	return runCapture(t, body, false)
}

// runCapture is run with Options.CaptureExtra set as given.
func runCapture(t *testing.T, body string, capture bool) (*fantasy.Response, []fantasy.Event, error) {
	t.Helper()
	s := &stream{model: "m", header: http.Header{}, capture: capture}
	var evs []fantasy.Event
	var acc fantasy.Accumulator
	var err error
	s.run(sse.NewReader(strings.NewReader(body)), func(e fantasy.Event, e2 error) bool {
		if err != nil {
			t.Fatal("yield after error")
		}
		if e2 != nil {
			err = e2
			return false
		}
		evs = append(evs, e)
		acc.Add(e)
		return true
	})
	return acc.Response(), evs, err
}

func TestStreamText(t *testing.T) {
	r, evs, err := run(t, sseBody(evCreated,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`,
		`{"type":"response.content_part.added","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"Hel","logprobs":[],"obfuscation":"x"}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"lo"}`,
		`{"type":"response.output_text.done","output_index":0,"content_index":0,"text":"Hello"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"Hello","annotations":[]}]}}`,
		evCompleted, "[DONE]"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Text() != "Hello" || r.Finish != fantasy.FinishStop || r.Info.FinishRaw != "completed" || r.Info.ID != "resp_1" || r.Info.Model != "m-2025" {
		t.Fatalf("%+v", r)
	}
	if want := (fantasy.Usage{InputTokens: 10, CacheReadTokens: 4, OutputTokens: 7, ReasoningTokens: 3}); r.Usage != want {
		t.Errorf("usage %+v", r.Usage)
	}
	if len(evs) != 7 { // start, part start, 2 deltas, part end, usage, finish
		t.Errorf("%d events", len(evs))
	}
}

func TestStreamReasoningThenCall(t *testing.T) {
	r, _, err := run(t, sseBody(evCreated,
		// The added item carries a placeholder; done is the source of truth (v1 #406).
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","encrypted_content":"partial","summary":[]}}`,
		`{"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"one"}`,
		`{"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":1,"part":{"type":"summary_text","text":""}}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":1,"delta":"two"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","encrypted_content":"final","summary":[{"type":"summary_text","text":"one"},{"type":"summary_text","text":"two"}]}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"add","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"a\":"}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"1}"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"add","arguments":"{\"a\":1}","status":"completed"}}`,
		evCompleted))
	if err != nil {
		t.Fatal(err)
	}
	p := r.Message.Parts
	if len(p) != 2 || r.Finish != fantasy.FinishToolCalls {
		t.Fatalf("%+v", r)
	}
	rs := p[0].Reasoning
	if rs.Text != "one\n\ntwo" || string(rs.Encrypted) != "final" || rs.ID != "rs_1" || rs.Producer != "responses:m" {
		t.Errorf("reasoning %+v", rs)
	}
	if tc := p[1].ToolCall; tc.ID != "call_1" || tc.Name != "add" || string(tc.Input) != `{"a":1}` || tc.Invalid {
		t.Errorf("call %+v", tc)
	}
}

func TestStreamTruncatedCall(t *testing.T) {
	r, _, err := run(t, sseBody(evCreated,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"note"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"text\":\"1,2"}`,
		`{"type":"response.incomplete","response":{"id":"resp_1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":5,"output_tokens":40}}}`))
	if err != nil {
		t.Fatal(err)
	}
	tc := r.Message.Parts[0].ToolCall
	if r.Finish != fantasy.FinishLength || r.Info.FinishRaw != "max_output_tokens" || !tc.Invalid || string(tc.Input) != `"{\"text\":\"1,2"` {
		t.Errorf("finish %v call %+v input %s", r.Finish, tc, tc.Input)
	}
}

func TestStreamParts(t *testing.T) {
	for name, tc := range map[string]struct {
		events []string
		check  func(*fantasy.Response) bool
	}{
		"refusal": {[]string{
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message"}}`,
			`{"type":"response.refusal.delta","output_index":0,"delta":"I can't"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","content":[{"type":"refusal","refusal":"I can't"}]}}`,
		}, func(r *fantasy.Response) bool {
			return r.Text() == "I can't" && r.Finish == fantasy.FinishContentFilter
		}},
		"gpt-oss reasoning_text": {[]string{
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`,
			`{"type":"response.reasoning_text.delta","output_index":0,"content_index":0,"delta":"think"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"think"}]}}`,
		}, func(r *fantasy.Response) bool {
			rs := r.Message.Parts[0].Reasoning
			return rs.Text == "think" && rs.Encrypted == nil
		}},
		"done without deltas": {[]string{
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"whole"}]}}`,
		}, func(r *fantasy.Response) bool { return r.Text() == "whole" }},
		"web search": {[]string{
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"in_progress","action":{"type":"search"}}}`,
			`{"type":"response.web_search_call.completed","output_index":0,"item_id":"ws_1"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"q"}}}`,
		}, func(r *fantasy.Response) bool {
			p := r.Message.Parts[0].Provider
			return p.Type == "web_search_call" && strings.Contains(string(p.Data), `"query":"q"`) && r.Finish == fantasy.FinishStop
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, err := run(t, sseBody(append(append([]string{evCreated}, tc.events...), evCompleted)...))
			if err != nil || !tc.check(r) {
				t.Fatalf("%v %s", err, mustJSON(r))
			}
		})
	}
}

func TestStreamErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		kind fantasy.ErrorKind
		code string
	}{
		"flat error event":   {sseBody(evCreated, `{"type":"error","code":"rate_limit_exceeded","message":"slow down","param":null,"sequence_number":2}`), fantasy.ErrRateLimit, "rate_limit_exceeded"},
		"nested error event": {sseBody(`{"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"too long"}}`), fantasy.ErrContextOverflow, "context_length_exceeded"},
		"failed":             {sseBody(evCreated, `{"type":"response.failed","response":{"id":"r","status":"failed","error":{"code":"server_error","message":"boom"}}}`), fantasy.ErrTransient, "server_error"},
		"failed, no code":    {sseBody(evCreated, `{"type":"response.failed","response":{"id":"r","status":"failed","error":{"message":"?"}}}`), fantasy.ErrUnknown, ""},
		"encrypted rejected": {sseBody(`{"type":"error","code":"invalid_encrypted_content","message":"The encrypted content could not be verified."}`), fantasy.ErrReasoningRejected, "invalid_encrypted_content"},
		"quota":              {sseBody(`{"type":"error","code":"insufficient_quota","message":"no"}`), fantasy.ErrQuota, "insufficient_quota"},
		"cut off":            {sseBody(evCreated), fantasy.ErrTransient, ""},
		"malformed":          {"data: {\"type\":\n\n", fantasy.ErrUnknown, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := run(t, tc.body)
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok || fe.Kind != tc.kind || fe.Code != tc.code || fe.API != API {
				t.Fatalf("%#v", err)
			}
		})
	}
}

func TestStatusErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		kind   fantasy.ErrorKind
	}{
		"bad key":   {401, `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","param":null,"code":"invalid_api_key"}}`, fantasy.ErrAuth},
		"quota":     {429, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`, fantasy.ErrQuota},
		"rate":      {429, `{"error":{"message":"Rate limit reached","type":"requests","code":"rate_limit_exceeded"}}`, fantasy.ErrRateLimit},
		"overflow":  {400, `{"error":{"message":"Your input exceeds the context window of this model.","type":"invalid_request_error","code":"context_length_exceeded","param":"input"}}`, fantasy.ErrContextOverflow},
		"encrypted": {400, `{"error":{"message":"The encrypted content for item rs_1 could not be verified.","type":"invalid_request_error","code":"invalid_encrypted_content"}}`, fantasy.ErrReasoningRejected},
		// Bedrock sends a generic code for tampered reasoning.
		"bedrock encrypted": {400, `{"error":{"message":"invalid encrypted reasoning","type":"invalid_request_error","param":null,"code":"validation_error"}}`, fantasy.ErrReasoningRejected},
		"codex usage limit": {429, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"plus","resets_at":1797559685,"resets_in_seconds":3015}}`, fantasy.ErrQuota},
		"codex detail":      {400, `{"detail":"Store must be set to false"}`, fantasy.ErrInvalidRequest},
		"codex model":       {400, `{"detail":"The 'gpt-nope' model is not supported.","error":{"type":"invalid_request_error","code":"model_not_found","message":"The 'gpt-nope' model is not supported."}}`, fantasy.ErrNotFound},
		"server":            {500, `{"error":{"message":"oops","type":"server_error","code":"server_error"}}`, fantasy.ErrTransient},
		"html":              {502, `<html>bad gateway</html>`, fantasy.ErrTransient},
	} {
		t.Run(name, func(t *testing.T) {
			fe := classifyStatus(&transport.StatusError{Status: tc.status, Header: http.Header{"X-Request-Id": {"req_1"}}, Body: []byte(tc.body)})
			if fe.Kind != tc.kind || fe.Message == "" || fe.RequestID != "req_1" {
				t.Fatalf("%#v", fe)
			}
			if name == "codex usage limit" && fe.RetryAfter.Seconds() != 3015 {
				t.Errorf("retry after %v", fe.RetryAfter)
			}
		})
	}
}

// closer records whether the body was closed.
type closer struct {
	io.Reader
	closed *atomic.Bool
}

func (c closer) Close() error { c.closed.Store(true); return nil }

type fixed struct {
	body   string
	ct     string
	closed *atomic.Bool
	sent   *[]byte
}

func (f fixed) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if f.sent != nil {
		*f.sent = b
	}
	ct := f.ct
	if ct == "" {
		ct = "text/event-stream"
	}
	var c atomic.Bool
	if f.closed == nil {
		f.closed = &c
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: closer{strings.NewReader(f.body), f.closed}, Request: r}, nil
}

func TestBreakClosesBody(t *testing.T) {
	var closed atomic.Bool
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: fixed{body: sseBody(evCreated,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message"}}`,
		`{"type":"response.output_text.delta","output_index":0,"delta":"a"}`), closed: &closed}}}}
	for ev := range c.Stream(t.Context(), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if ev.Kind == fantasy.EventTextDelta {
			break
		}
	}
	if !closed.Load() {
		t.Error("body not closed after break")
	}
}

func TestJSONReply(t *testing.T) {
	var sent []byte
	body := `{"id":"resp_1","object":"response","model":"m","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},
	"output":[{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"e"},{"id":"fc_1","type":"function_call","status":"incomplete","call_id":"c","name":"n","arguments":"{\"a\""}],
	"usage":{"input_tokens":1,"output_tokens":2}}`
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: fixed{body: body, ct: "application/json", sent: &sent}}}}
	r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	tc := r.Message.Parts[1].ToolCall
	if r.Finish != fantasy.FinishLength || !tc.Invalid || string(r.Message.Parts[0].Reasoning.Encrypted) != "e" {
		t.Fatalf("%s", mustJSON(r))
	}
	if !bytes.Contains(sent, []byte(`"stream":true`)) || !bytes.Contains(sent, []byte(`"store":false`)) {
		t.Errorf("sent %s", sent)
	}
}
