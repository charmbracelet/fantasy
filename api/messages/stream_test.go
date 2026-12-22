package messages

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// fake answers every request with one canned response.
type fake struct {
	status int
	ctype  string
	body   string
	header http.Header
	sent   []*http.Request
	bodies [][]byte
}

func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	f.sent = append(f.sent, r)
	f.bodies = append(f.bodies, b)
	h := http.Header{"Content-Type": {f.ctype}}
	for k, v := range f.header {
		h[k] = v
	}
	return &http.Response{StatusCode: f.status, Header: h, Body: io.NopCloser(strings.NewReader(f.body)), Request: r}, nil
}

func client(f *fake) *Client {
	if f.status == 0 {
		f.status = 200
	}
	if f.ctype == "" {
		f.ctype = "text/event-stream"
	}
	return &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: f}}}
}

func sseBody(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "event: x\ndata: %s\n\n", e)
	}
	return b.String()
}

const (
	evStart = `{"type":"message_start","message":{"id":"msg_1","model":"claude-x","usage":{"input_tokens":10,"cache_creation_input_tokens":5,"cache_read_input_tokens":100,"output_tokens":1}}}`
	evStop  = `{"type":"message_stop"}`
)

func collect(t *testing.T, seq func(func(fantasy.Event, error) bool)) ([]fantasy.Event, error) {
	t.Helper()
	var evs []fantasy.Event
	for ev, err := range seq {
		if err != nil {
			return evs, err
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

func TestStreamBlocks(t *testing.T) {
	f := &fake{body: sseBody(evStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hm"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln\u0000"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"ENC"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"server_tool_use","id":"s","name":"web_search","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"q\":"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"x\"}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"ping"}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"a\"b"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"t1","name":"read","input":{}}}`,
		`{"type":"content_block_delta","index":4,"delta":{"type":"input_json_delta","partial_json":"{\"p\":"}}`,
		`{"type":"content_block_delta","index":4,"delta":{"type":"input_json_delta","partial_json":"1}"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":42}}`,
		evStop)}
	r, err := fantasy.Generate(t.Context(), client(f), &fantasy.Request{Model: "req-model"})
	if err != nil {
		t.Fatal(err)
	}
	// Producer names the requested model; Info.Model the served one.
	want := []fantasy.Part{
		{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "hm", Signature: []byte("c2ln\x00"), Producer: "messages:req-model"}},
		{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Encrypted: []byte("ENC"), Producer: "messages:req-model"}},
		{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: "messages:req-model", Type: "server_tool_use",
			Data: jsontext.Value(`{"type":"server_tool_use","id":"s","name":"web_search","input":{"q":"x"}}`)}},
		fantasy.TextPart(`a"b`),
		// Never closed by content_block_stop: cut off even though the
		// arguments happen to parse.
		fantasy.ToolCallPart(fantasy.ToolCall{ID: "t1", Name: "read", Input: jsontext.Value(`"{\"p\":1}"`), Invalid: true}),
	}
	if !reflect.DeepEqual(r.Message.Parts, want) {
		t.Fatalf("parts:\n got %s\nwant %s", mustJSON(r.Message.Parts), mustJSON(want))
	}
	if r.Finish != fantasy.FinishLength {
		t.Fatalf("finish %v", r.Finish)
	}
	wantU := fantasy.Usage{InputTokens: 115, CacheReadTokens: 100, CacheWriteTokens: 5, OutputTokens: 42}
	if r.Usage != wantU {
		t.Fatalf("usage %+v", r.Usage)
	}
	if r.Info.ID != "msg_1" || r.Info.Model != "claude-x" {
		t.Fatalf("info %+v", r.Info)
	}
}

func TestStreamContractOrder(t *testing.T) {
	f := &fake{body: sseBody(evStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
		evStop)}
	evs, err := collect(t, client(f).Stream(t.Context(), &fantasy.Request{}))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []fantasy.EventKind
	for _, e := range evs {
		kinds = append(kinds, e.Kind)
	}
	want := []fantasy.EventKind{fantasy.EventStart, fantasy.EventUsage, fantasy.EventPartStart, fantasy.EventTextDelta,
		fantasy.EventPartEnd, fantasy.EventUsage, fantasy.EventFinish}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds %v", kinds)
	}
	if u := evs[1].Usage; *u != (fantasy.Usage{InputTokens: 115, CacheReadTokens: 100, CacheWriteTokens: 5}) {
		t.Fatalf("start usage %+v", u)
	}
	if u := evs[5].Usage; *u != (fantasy.Usage{OutputTokens: 3}) {
		t.Fatalf("delta usage %+v", u)
	}
	if fin := evs[6]; fin.Info == nil || fin.Info.FinishRaw != "end_turn" {
		t.Fatalf("finish info %+v", fin.Info)
	}
}

func TestFinishReasons(t *testing.T) {
	for stop, want := range map[string]fantasy.FinishReason{
		"end_turn": fantasy.FinishStop, "stop_sequence": fantasy.FinishStop, "max_tokens": fantasy.FinishLength,
		"tool_use": fantasy.FinishToolCalls, "refusal": fantasy.FinishContentFilter, "pause_turn": fantasy.FinishUnknown,
		"content_filtered": fantasy.FinishContentFilter, "guardrail_intervened": fantasy.FinishContentFilter, "": fantasy.FinishUnknown,
	} {
		if got := finishReason(stop); got != want {
			t.Errorf("%q: %v, want %v", stop, got, want)
		}
	}
}

func TestStreamErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		kind   fantasy.ErrorKind
		events int // events before the error
	}{
		{"overloaded", 529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"},"request_id":"req_1"}`, fantasy.ErrOverloaded, 0},
		{"rate limit", 429, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`, fantasy.ErrRateLimit, 0},
		{"auth", 401, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, fantasy.ErrAuth, 0},
		{"permission", 403, `{"type":"error","error":{"type":"permission_error","message":"no"}}`, fantasy.ErrAuth, 0},
		{"not found", 404, `{"type":"error","error":{"type":"not_found_error","message":"model: x"}}`, fantasy.ErrNotFound, 0},
		{"too large", 413, `{"type":"error","error":{"type":"request_too_large","message":"Request exceeds the maximum allowed number of bytes."}}`, fantasy.ErrContextOverflow, 0},
		{"prompt too long", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, fantasy.ErrContextOverflow, 0},
		{"bad signature", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid ` + "`signature`" + ` in ` + "`thinking`" + ` block"}}`, fantasy.ErrReasoningRejected, 0},
		{"modified thinking", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.3.content.1: ` + "`thinking`" + ` or ` + "`redacted_thinking`" + ` blocks in the latest assistant message cannot be modified."}}`, fantasy.ErrReasoningRejected, 0},
		{"invalid", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: field required"}}`, fantasy.ErrInvalidRequest, 0},
		{"html", 502, `<html>bad gateway</html>`, fantasy.ErrTransient, 0},
		{"mid-stream", 200, sseBody(evStart,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`,
			`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`), fantasy.ErrOverloaded, 4},
		{"truncated", 200, sseBody(evStart), fantasy.ErrTransient, 2},
		{"malformed", 200, sseBody(evStart, `{"type":`), fantasy.ErrUnknown, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fake{status: c.status, body: c.body, header: http.Header{"Request-Id": {"req_h"}}}
			if c.status != 200 {
				f.ctype = "application/json"
			}
			evs, err := collect(t, client(f).Stream(t.Context(), &fantasy.Request{}))
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok {
				t.Fatalf("err = %T %v", err, err)
			}
			if fe.Kind != c.kind || fe.API != API || len(evs) != c.events {
				t.Fatalf("kind %v api %q after %d events: %v", fe.Kind, fe.API, len(evs), fe)
			}
			if c.status != 200 && (fe.Status != c.status || fe.RequestID != "req_h") {
				t.Fatalf("status %d request id %q", fe.Status, fe.RequestID)
			}
		})
	}
}

func TestBreakClosesBody(t *testing.T) {
	body := &closeSpy{Reader: strings.NewReader(sseBody(evStart, evStart, evStop))}
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body, Request: r}, nil
	})}}}
	for range c.Stream(t.Context(), &fantasy.Request{}) {
		break
	}
	if !body.closed {
		t.Fatal("body not closed after break")
	}
}

type closeSpy struct {
	io.Reader
	closed bool
}

func (c *closeSpy) Close() error { c.closed = true; return nil }

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAdapterHooks(t *testing.T) {
	// The shape a Bedrock adapter needs: model moves to the path, the body
	// gains anthropic_version, and events arrive in another framing.
	f := &fake{ctype: "application/vnd.amazon.eventstream", body: strings.Join([]string{
		evStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"content_filtered"},"usage":{"output_tokens":1}}`,
		evStop,
	}, "\n")}
	c := client(f)
	c.Adapter = Adapter{
		Prepare: func(_ context.Context, c *Call) error {
			r := c.Request
			c.Path = "/model/" + r.Model + "/invoke-with-response-stream"
			r.Model, r.Stream = "", false
			if r.Extra == nil {
				r.Extra = map[string]jsontext.Value{}
			}
			r.Extra["anthropic_version"] = jsontext.Value(`"bedrock-2023-05-31"`)
			c.Header.Del("Anthropic-Version") // Bedrock takes the version in the body
			return nil
		},
		Events: func(resp *http.Response) sse.Source { return &lines{s: bufioLines(resp.Body)} },
	}
	r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "anthropic.claude-x", Options: []fantasy.Option{&Options{Betas: []string{"a", "b"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Text() != "hi" || r.Finish != fantasy.FinishContentFilter {
		t.Fatalf("%q %v", r.Text(), r.Finish)
	}
	if got := f.sent[0].URL.Path; got != "/model/anthropic.claude-x/invoke-with-response-stream" {
		t.Fatalf("path %s", got)
	}
	if f.sent[0].Header.Get("Anthropic-Version") != "" {
		t.Fatal("Prepare could not remove a header")
	}
	if got := f.sent[0].Header.Get("Anthropic-Beta"); got != "a,b" {
		t.Fatalf("beta %q", got)
	}
	var body map[string]any
	json.Unmarshal(f.bodies[0], &body)
	if _, ok := body["model"]; ok || body["anthropic_version"] != "bedrock-2023-05-31" || body["stream"] != nil {
		t.Fatalf("body %s", f.bodies[0])
	}
}

func TestAdapterErrorAndJSON(t *testing.T) {
	f := &fake{status: 429, ctype: "application/json", body: `{"message":"slow down"}`}
	c := client(f)
	c.Adapter.Events = func(*http.Response) sse.Source { t.Fatal("Events on a JSON body"); return nil }
	c.Adapter.Error = func(se *transport.StatusError) error {
		return &fantasy.Error{Kind: fantasy.ErrQuota, API: "host", Status: se.Status, Body: se.Body}
	}
	_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m"})
	if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe.API != "host" || fe.Kind != fantasy.ErrQuota || string(fe.Body) != f.body {
		t.Fatalf("Adapter.Error not used: %v", err)
	}
	// A 2xx JSON body is a Response even when Events is set.
	f.status = 200
	f.body = `{"id":"m1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m"})
	if err != nil || r.Text() != "ok" {
		t.Fatal(r, err)
	}
}

// lines is a Source with one JSON payload per line, standing in for
// eventstream framing.
type lines struct {
	s    [][]byte
	cur  []byte
	next int
}

func bufioLines(r io.Reader) [][]byte {
	b, _ := io.ReadAll(r)
	return bytes.Split(b, []byte("\n"))
}

func (l *lines) Next() bool {
	if l.next >= len(l.s) {
		return false
	}
	l.cur = l.s[l.next]
	l.next++
	return true
}
func (l *lines) Event() []byte { return nil }
func (l *lines) Data() []byte  { return l.cur }
func (l *lines) Err() error    { return nil }

func TestSignatureRoundTrip(t *testing.T) {
	// A signature arrives as a JSON string, is stored as its bytes,
	// persisted with fantasy's JSON and replayed byte-identically.
	sigs := []string{"EtYDCkYICxgCKkAVHEWRYo6RgSMs4ZZDX4gW16kdfp2E/+==", "nul\x00inside", "ctl\x01\x1f\u2028é😀", `quote"back\slash`}
	for _, sig := range sigs {
		quoted, _ := jsontext.AppendQuote(nil, sig)
		f := &fake{body: sseBody(evStart,
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":`+string(quoted)+`}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, evStop)}
		r, err := fantasy.Generate(t.Context(), client(f), &fantasy.Request{})
		if err != nil {
			t.Fatal(err)
		}
		stored, _ := json.Marshal(r.Message)
		var back fantasy.Message
		if err := json.Unmarshal(stored, &back); err != nil {
			t.Fatal(err)
		}
		if got := back.Parts[0].Reasoning.Signature; string(got) != sig {
			t.Fatalf("persisted %q, want %q", got, sig)
		}
		w, err := NewRequest(&fantasy.Request{Messages: []fantasy.Message{fantasy.User("q"), back}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, release, _ := encode(w, nil)
		var req struct {
			Messages []struct {
				Content []struct {
					Signature jsontext.Value `json:"signature"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		release()
		var replayed string
		json.Unmarshal(req.Messages[1].Content[0].Signature, &replayed)
		if replayed != sig || !bytes.Equal(req.Messages[1].Content[0].Signature, quoted) {
			t.Fatalf("replayed %s, want %s", req.Messages[1].Content[0].Signature, quoted)
		}
	}

	// Bytes JSON strings cannot carry survive persistence, and replay
	// refuses them as rejected reasoning instead of mangling them.
	bad := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{{Kind: fantasy.PartReasoning,
		Reasoning: &fantasy.Reasoning{Signature: []byte{0, 0xff, 0xfe, 'x'}, Producer: "messages:m"}}}}
	stored, _ := json.Marshal(bad)
	var back fantasy.Message
	json.Unmarshal(stored, &back)
	if !bytes.Equal(back.Parts[0].Reasoning.Signature, []byte{0, 0xff, 0xfe, 'x'}) {
		t.Fatalf("persisted %q", back.Parts[0].Reasoning.Signature)
	}
	if _, err := NewRequest(&fantasy.Request{Messages: []fantasy.Message{back}}, nil); fantasy.KindOf(err) != fantasy.ErrReasoningRejected {
		t.Fatalf("err %v", err)
	}
}

func TestStreamEventDecode(t *testing.T) {
	var e StreamEvent
	in := `{"delta":{"partial_json":"{\"a\u0022\\","type":"input_json_delta"},"index":3,"type":"content_block_delta","extra":[1,{"x":null}]}`
	if err := json.Unmarshal([]byte(in), &e); err != nil {
		t.Fatal(err)
	}
	if e.Type != EventContentBlockDelta || e.Index != 3 || e.Delta.Type != DeltaInputJSON || e.Delta.PartialJSON != `{"a"\` {
		t.Fatalf("%+v", e)
	}
}

func TestInvalidToolInput(t *testing.T) {
	// max_tokens cut the arguments short: Input keeps them as a JSON string.
	f := &fake{body: sseBody(evStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"read","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"p\":"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":42}}`,
		evStop)}
	r, err := fantasy.Generate(t.Context(), client(f), &fantasy.Request{})
	if err != nil {
		t.Fatal(err)
	}
	c := r.Message.Parts[0].ToolCall
	if !c.Invalid || string(c.Input) != `"{\"p\":"` || !c.Input.IsValid() {
		t.Fatalf("%+v %s", c, c.Input)
	}
}

func TestStreamJSONParity(t *testing.T) {
	// The same answer as SSE and as one JSON body must yield the same
	// events: both go through stream.handle with the same block split.
	srv := `{"type":"server_tool_use","id":"s1","name":"web_search","input":{"q":"x"},"caller":{"type":"direct"}}`
	res := `{"type":"web_search_tool_result","tool_use_id":"s1","content":[{"type":"web_search_result","url":"u","encrypted_content":"e"}]}`
	sse := sseBody(evStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hm"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"ENC"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"server_tool_use","id":"s1","name":"web_search","input":{},"caller":{"type":"direct"}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"x\"}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":`+res+`}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":4,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":4}`,
		`{"type":"content_block_start","index":5,"content_block":{"type":"tool_use","id":"t1","name":"read","input":{}}}`,
		`{"type":"content_block_delta","index":5,"delta":{"type":"input_json_delta","partial_json":"{\"p\":1}"}}`,
		`{"type":"content_block_stop","index":5}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
		evStop)
	body := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","stop_reason":"tool_use",` +
		`"usage":{"input_tokens":10,"cache_creation_input_tokens":5,"cache_read_input_tokens":100,"output_tokens":9},"content":[` +
		`{"type":"thinking","thinking":"hm","signature":"sig"},{"type":"redacted_thinking","data":"ENC"},` + srv + `,` + res + `,` +
		`{"type":"text","text":"hi","citations":null},{"type":"tool_use","id":"t1","name":"read","input":{"p":1}}]}`

	norm := func(evs []fantasy.Event) []string {
		var out []string
		for _, e := range evs {
			e.Info = nil // headers differ by Content-Type
			if e.Part != nil && e.Part.Provider != nil {
				p := *e.Part
				p.Provider = &fantasy.ProviderBlock{Producer: p.Provider.Producer, Type: p.Provider.Type, Data: jsontext.Value(canon(p.Provider.Data))}
				e.Part = &p
			}
			out = append(out, mustJSON(e))
		}
		return out
	}
	got := map[string][]string{}
	for ctype, b := range map[string]string{"text/event-stream": sse, "application/json": body} {
		evs, err := collect(t, client(&fake{ctype: ctype, body: b}).Stream(t.Context(), &fantasy.Request{Model: "claude-x"}))
		if err != nil {
			t.Fatalf("%s: %v", ctype, err)
		}
		got[ctype] = norm(evs)
	}
	s, j := got["text/event-stream"], got["application/json"]
	if !reflect.DeepEqual(s, j) {
		t.Fatalf("sse:\n%s\njson:\n%s", strings.Join(s, "\n"), strings.Join(j, "\n"))
	}
	if !strings.Contains(strings.Join(s, ""), `"kind":"provider"`) {
		t.Fatal("no provider parts")
	}
}

// holdBody keeps request bodies to read after RoundTrip returns, as an
// HTTP/2 transport may, and answers with resp.
type holdBody struct {
	bodies []io.Reader
	status int
	body   string
}

func (h *holdBody) RoundTrip(r *http.Request) (*http.Response, error) {
	h.bodies = append(h.bodies, r.Body)
	return &http.Response{StatusCode: h.status, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(h.body)), Request: r}, nil
}

func TestBufferNotReusedWhileHeld(t *testing.T) {
	big := strings.Repeat("x", 64<<10)
	complete := sseBody(evStart, `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, evStop)
	for _, c := range []struct {
		name   string
		status int
		body   string
		brk    bool
	}{
		{"status error", 500, `{"type":"error","error":{"type":"api_error","message":"x"}}`, false},
		{"stream error", 200, sseBody(evStart, `{"type":"error","error":{"type":"overloaded_error","message":"x"}}`), false},
		{"truncated", 200, sseBody(evStart), false},
		{"early break", 200, complete, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := &holdBody{status: c.status, body: c.body}
			cl := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: h}}}
			for range cl.Stream(t.Context(), &fantasy.Request{Model: "first", Messages: []fantasy.Message{fantasy.User(big)}}) {
				if c.brk {
					break
				}
			}
			// A complete request in between would reuse a released buffer.
			h.status, h.body = 200, complete
			for range cl.Stream(t.Context(), &fantasy.Request{Model: "second", Messages: []fantasy.Message{fantasy.User("y")}}) {
			}
			b, _ := io.ReadAll(h.bodies[0])
			var r Request
			if err := json.Unmarshal(b, &r); err != nil || r.Model != "first" || r.Messages[0].Content[0].Text != big {
				t.Fatalf("held body changed: %v %.80s", err, b)
			}
		})
	}
}

func TestReplyTrailingData(t *testing.T) {
	reply := `{"id":"m","type":"message","role":"assistant","model":"x","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"output_tokens":1}}`
	for body, ok := range map[string]bool{
		reply:               true,
		reply + " \n":       true,
		reply + " " + reply: false,
		reply + "junk":      false,
		reply + "]":         false,
		reply[:40]:          false,
	} {
		_, err := collect(t, client(&fake{ctype: "application/json", body: body}).Stream(t.Context(), &fantasy.Request{}))
		if (err == nil) != ok {
			t.Errorf("%q: err %v", body[max(0, len(body)-12):], err)
		}
		if err != nil && body != reply[:40] && fantasy.KindOf(err) != fantasy.ErrUnknown {
			t.Errorf("trailing data: kind %v", fantasy.KindOf(err))
		}
	}
}

func TestMaxTokensInsideToolCall(t *testing.T) {
	// Recorded live: max_tokens hit inside a tool_use block, which then got
	// an empty partial_json and no content_block_stop.
	is, err := cassette.Load("../../testdata/cassettes/v2/anthropic/max_tokens_tool.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{body: string(is[0].ResponseBody())}
	r, err := fantasy.Generate(t.Context(), client(f), &fantasy.Request{Model: "claude-haiku-4-5-20251001"})
	if err != nil {
		t.Fatal(err)
	}
	c := r.Message.Parts[0].ToolCall
	if r.Finish != fantasy.FinishLength || c == nil || !c.Invalid || string(c.Input) != `""` || c.Name != "save_note" {
		t.Fatalf("finish %v, call %+v input %s", r.Finish, c, c.Input)
	}

	// The non-streamed reply has no stop events to go by: a max_tokens stop
	// with a trailing tool_use marks that call cut, and only that one.
	reply := `{"id":"m","type":"message","role":"assistant","model":"x","stop_reason":"%s","usage":{"output_tokens":40},"content":[` +
		`{"type":"tool_use","id":"a","name":"n","input":{"q":1}},{"type":"tool_use","id":"b","name":"n","input":{}}]}`
	for stop, wantB := range map[string]fantasy.ToolCall{
		"max_tokens": {ID: "b", Name: "n", Input: jsontext.Value(`"{}"`), Invalid: true},
		// The other token limit cuts a call just the same.
		"model_context_window_exceeded": {ID: "b", Name: "n", Input: jsontext.Value(`"{}"`), Invalid: true},

		"tool_use": {ID: "b", Name: "n", Input: jsontext.Value(`{}`)},
	} {
		r, err := fantasy.Generate(t.Context(), client(&fake{ctype: "application/json", body: fmt.Sprintf(reply, stop)}), &fantasy.Request{})
		if err != nil {
			t.Fatal(err)
		}
		a, b := r.Message.Parts[0].ToolCall, r.Message.Parts[1].ToolCall
		if a.Invalid || string(a.Input) != `{"q":1}` || !reflect.DeepEqual(*b, wantB) {
			t.Errorf("%s: a %+v %s, b %+v %s", stop, a, a.Input, b, b.Input)
		}
	}
}

// TestKeepalive checks that SSE comments and Anthropic pings surface as
// bare EventKeepalive, which the contract allows anywhere before the end.
func TestKeepalive(t *testing.T) {
	f := &fake{body: ": hi\n\n" + sseBody(evStart, `{"type":"ping"}`, evStop)}
	evs, err := collect(t, fantasytest.Check(t, API, client(f)).Stream(t.Context(), &fantasy.Request{Model: "m"}))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []fantasy.EventKind
	for _, ev := range evs {
		if ev.Kind == fantasy.EventKeepalive || ev.Kind == fantasy.EventStart || ev.Kind == fantasy.EventFinish {
			kinds = append(kinds, ev.Kind)
		}
	}
	want := []fantasy.EventKind{fantasy.EventKeepalive, fantasy.EventStart, fantasy.EventKeepalive, fantasy.EventFinish}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds %v", kinds)
	}
}
