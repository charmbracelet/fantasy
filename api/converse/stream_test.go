package converse

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// ev is one event as the eventstream carries it: the :event-type header
// and the payload.
type ev struct{ typ, data string }

// source is an sse.Source over events, standing in for the bedrock
// eventstream decoder (whose framing adapters/bedrock tests).
type source struct {
	evs []ev
	i   int
	err error
}

func (s *source) Next() bool {
	if s.i >= len(s.evs) {
		return false
	}
	s.i++
	return true
}
func (s *source) Event() []byte { return []byte(s.evs[s.i-1].typ) }
func (s *source) Data() []byte  { return []byte(s.evs[s.i-1].data) }
func (s *source) Err() error    { return s.err }

var _ sse.Source = (*source)(nil)

func collect(t *testing.T, s *stream, src sse.Source) ([]fantasy.Event, error) {
	t.Helper()
	var out []fantasy.Event
	var err error
	s.run(src, func(e fantasy.Event, e2 error) bool {
		if err != nil {
			t.Fatal("yield after error")
		}
		if e2 != nil {
			err = e2
			return false
		}
		out = append(out, e)
		return true
	})
	return out, err
}

func accumulate(evs []fantasy.Event) *fantasy.Response {
	var a fantasy.Accumulator
	for _, e := range evs {
		a.Add(e)
	}
	return a.Response()
}

// Payloads below are copied from live responses (padding shortened).
var (
	evStart = ev{EventMessageStart, `{"p":"abcd","role":"assistant"}`}
	evMeta  = ev{EventMetadata, `{"metrics":{"latencyMs":546},"p":"ab","usage":{"inputTokens":2,"outputTokens":20,"serverToolUsage":{},"totalTokens":22}}`}
)

func TestStreamText(t *testing.T) {
	src := &source{evs: []ev{evStart,
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"Hello"},"p":"abcdefg"}`},
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":" w\u00f6rld"},"p":"a"}`},
		{EventContentBlockStop, `{"contentBlockIndex":0,"p":"abc"}`},
		{EventMessageStop, `{"p":"ab","stopReason":"max_tokens"}`},
		evMeta,
	}}
	h := http.Header{"X-Amzn-Requestid": {"req-1"}}
	evs, err := collect(t, &stream{model: "m", header: h}, src)
	if err != nil {
		t.Fatal(err)
	}
	kinds := []fantasy.EventKind{fantasy.EventStart, fantasy.EventPartStart, fantasy.EventTextDelta, fantasy.EventTextDelta,
		fantasy.EventPartEnd, fantasy.EventUsage, fantasy.EventFinish}
	if len(evs) != len(kinds) {
		t.Fatalf("got %d events %+v", len(evs), evs)
	}
	for i, k := range kinds {
		if evs[i].Kind != k {
			t.Fatalf("event %d is %v, want %v", i, evs[i].Kind, k)
		}
	}
	r := accumulate(evs)
	if r.Text() != "Hello wörld" || r.Finish != fantasy.FinishLength || r.Info.FinishRaw != "max_tokens" || r.Info.ID != "req-1" || r.Info.Model != "m" {
		t.Fatalf("response %+v", r)
	}
	if r.Usage != (fantasy.Usage{InputTokens: 2, OutputTokens: 20}) {
		t.Fatalf("usage %+v", r.Usage)
	}
}

func TestStreamReasoningAndTool(t *testing.T) {
	src := &source{evs: []ev{evStart,
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"think"}},"p":"x"}`},
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"ing"}},"p":"x"}`},
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"reasoningContent":{"signature":"EoYD"}},"p":"x"}`},
		{EventContentBlockStop, `{"contentBlockIndex":0}`},
		{EventContentBlockStart, `{"contentBlockIndex":1,"p":"a","start":{"toolUse":{"name":"add","toolUseId":"tooluse_1","type":"tool_use"}}}`},
		{EventContentBlockDelta, `{"contentBlockIndex":1,"delta":{"toolUse":{"input":""}}}`},
		{EventContentBlockDelta, `{"contentBlockIndex":1,"delta":{"toolUse":{"input":"{\"a\": 2"}}}`},
		{EventContentBlockDelta, `{"contentBlockIndex":1,"delta":{"toolUse":{"input":", \"b\": 3}"}}}`},
		{EventContentBlockStop, `{"contentBlockIndex":1}`},
		{EventContentBlockDelta, `{"contentBlockIndex":2,"delta":{"reasoningContent":{"redactedContent":"AQID"}}}`},
		{EventContentBlockStop, `{"contentBlockIndex":2}`},
		{EventMessageStop, `{"stopReason":"tool_use"}`},
		{EventMetadata, `{"usage":{"inputTokens":8,"outputTokens":4,"totalTokens":9013,"cacheReadInputTokens":9001,"cacheWriteInputTokens":0}}`},
	}}
	evs, err := collect(t, &stream{model: "us.anthropic.claude"}, src)
	if err != nil {
		t.Fatal(err)
	}
	r := accumulate(evs)
	if len(r.Message.Parts) != 3 {
		t.Fatalf("parts %+v", r.Message.Parts)
	}
	rs := r.Message.Parts[0].Reasoning
	if rs.Text != "thinking" || string(rs.Signature) != "EoYD" || rs.Producer != "converse:us.anthropic.claude" {
		t.Fatalf("reasoning %+v", rs)
	}
	tc := r.Message.Parts[1].ToolCall
	if tc.ID != "tooluse_1" || tc.Name != "add" || string(tc.Input) != `{"a": 2, "b": 3}` || tc.Invalid {
		t.Fatalf("tool call %+v", tc)
	}
	if red := r.Message.Parts[2].Reasoning; !bytes.Equal(red.Encrypted, []byte{1, 2, 3}) {
		t.Fatalf("redacted %+v", red)
	}
	if r.Finish != fantasy.FinishToolCalls {
		t.Fatal(r.Finish)
	}
	// Converse's inputTokens excludes the cache; fantasy's includes it.
	if r.Usage != (fantasy.Usage{InputTokens: 9009, CacheReadTokens: 9001, OutputTokens: 4}) {
		t.Fatalf("usage %+v", r.Usage)
	}
}

// TestStreamEmptyBlocks: gpt-oss opens with an empty text block, then
// reasoning, then text. Empty blocks never become parts.
func TestStreamEmptyBlocks(t *testing.T) {
	src := &source{evs: []ev{evStart,
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":""}}`},
		{EventContentBlockStop, `{"contentBlockIndex":0}`},
		{EventContentBlockDelta, `{"contentBlockIndex":1,"delta":{"reasoningContent":{"text":"The user asks"}}}`},
		{EventContentBlockStop, `{"contentBlockIndex":1}`},
		{EventContentBlockDelta, `{"contentBlockIndex":2,"delta":{"text":"5"}}`},
		{EventContentBlockStop, `{"contentBlockIndex":2}`},
		{EventMessageStop, `{"stopReason":"end_turn"}`},
	}}
	evs, err := collect(t, &stream{model: "m"}, src)
	if err != nil {
		t.Fatal(err)
	}
	r := accumulate(evs)
	if len(r.Message.Parts) != 2 || r.Message.Parts[0].Kind != fantasy.PartReasoning || r.Text() != "5" {
		t.Fatalf("parts %+v", r.Message.Parts)
	}
	for _, e := range evs {
		if e.Kind == fantasy.EventPartStart && e.Index > 1 {
			t.Fatalf("index %d is not dense", e.Index)
		}
	}
}

// TestStreamTruncatedTool: a tool call closed by messageStop instead of its
// own contentBlockStop is incomplete, even when its input parses.
func TestStreamTruncatedTool(t *testing.T) {
	src := &source{evs: []ev{evStart,
		{EventContentBlockStart, `{"contentBlockIndex":0,"start":{"toolUse":{"name":"note","toolUseId":"t1"}}}`},
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{}"}}}`},
		{EventMessageStop, `{"stopReason":"max_tokens"}`},
	}}
	evs, err := collect(t, &stream{model: "m"}, src)
	if err != nil {
		t.Fatal(err)
	}
	tc := accumulate(evs).Message.Parts[0].ToolCall
	if !tc.Invalid || string(tc.Input) != `"{}"` {
		t.Fatalf("tool call %+v", tc)
	}
}

// TestStreamToolStoppedThenCut: Bedrock sends contentBlockStop for a tool
// call cut by maxTokens, so only a length stop marks it incomplete; a call
// followed by another block or a tool_use stop is complete.
func TestStreamToolStoppedThenCut(t *testing.T) {
	call := func(i int, input string) []ev {
		return []ev{
			{EventContentBlockStart, fmt.Sprintf(`{"contentBlockIndex":%d,"start":{"toolUse":{"name":"note","toolUseId":"t%d"}}}`, i, i)},
			{EventContentBlockDelta, fmt.Sprintf(`{"contentBlockIndex":%d,"delta":{"toolUse":{"input":%q}}}`, i, input)},
			{EventContentBlockStop, fmt.Sprintf(`{"contentBlockIndex":%d}`, i)},
		}
	}
	for _, tc := range []struct {
		name  string
		evs   []ev
		stop  string
		want  []string // inputs
		inval []bool
	}{
		{"cut empty", call(0, ""), "max_tokens", []string{`""`}, []bool{true}},
		{"cut partial", call(0, `{"text":"1,2`), "max_tokens", []string{`"{\"text\":\"1,2"`}, []bool{true}},
		{"cut parses", call(0, `{}`), "model_context_window_exceeded", []string{`"{}"`}, []bool{true}},
		{"only the last is cut", append(call(0, `{"a":1}`), call(1, `{"b`)...), "max_tokens", []string{`{"a":1}`, `"{\"b"`}, []bool{false, true}},
		{"tool_use", append(call(0, `{"a":1}`), call(1, ``)...), "tool_use", []string{`{"a":1}`, `{}`}, []bool{false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evs := append([]ev{evStart}, tc.evs...)
			evs = append(evs, ev{EventMessageStop, `{"stopReason":"` + tc.stop + `"}`}, evMeta)
			out, err := collect(t, &stream{model: "m"}, &source{evs: evs})
			if err != nil {
				t.Fatal(err)
			}
			last := -1
			for _, e := range out {
				if e.Kind == fantasy.EventPartEnd || e.Kind == fantasy.EventPartStart {
					if e.Index < last {
						t.Fatalf("part %d event after part %d", e.Index, last)
					}
					last = e.Index
				}
			}
			ps := accumulate(out).Message.Parts
			if len(ps) != len(tc.want) {
				t.Fatalf("parts %+v", ps)
			}
			for i, p := range ps {
				if string(p.ToolCall.Input) != tc.want[i] || p.ToolCall.Invalid != tc.inval[i] {
					t.Errorf("call %d: input %s invalid %v, want %s %v", i, p.ToolCall.Input, p.ToolCall.Invalid, tc.want[i], tc.inval[i])
				}
			}
		})
	}
}

// TestNonStreamingCutTool: /converse ends a reply cut inside a tool call
// with stopReason max_tokens and the toolUse block last.
func TestNonStreamingCutTool(t *testing.T) {
	const body = `{"output":{"message":{"content":[{"text":"ok"},{"toolUse":{"toolUseId":"t1","name":"note","input":{}}}],"role":"assistant"}},"stopReason":"max_tokens","usage":{"inputTokens":9,"outputTokens":8,"totalTokens":17}}`
	r, err := fantasy.Generate(t.Context(), jsonClient(200, nil, body, nil), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	tc := r.Message.Parts[1].ToolCall
	if r.Finish != fantasy.FinishLength || !tc.Invalid || string(tc.Input) != `"{}"` {
		t.Fatalf("finish %v call %+v", r.Finish, tc)
	}
}

func TestStreamErrors(t *testing.T) {
	boom := &fantasy.Error{Kind: fantasy.ErrRateLimit, API: "bedrock", Code: "throttlingException"}
	for _, tc := range []struct {
		name string
		src  *source
		kind fantasy.ErrorKind
	}{
		{"exception from the decoder", &source{evs: []ev{evStart}, err: boom}, fantasy.ErrRateLimit},
		{"network", &source{evs: []ev{evStart}, err: io.ErrUnexpectedEOF}, fantasy.ErrTransient},
		{"no messageStop", &source{evs: []ev{evStart, {EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"a"}}`}}}, fantasy.ErrTransient},
		{"malformed", &source{evs: []ev{evStart, {EventContentBlockDelta, `{"contentBlockIndex":`}}}, fantasy.ErrUnknown},
		{"index", &source{evs: []ev{{EventContentBlockDelta, `{"contentBlockIndex":99999999,"delta":{"text":"a"}}`}}}, fantasy.ErrUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evs, err := collect(t, &stream{model: "m"}, tc.src)
			if fantasy.KindOf(err) != tc.kind {
				t.Fatalf("err %v, want %v", err, tc.kind)
			}
			if _, ok := errors.AsType[*fantasy.Error](err); !ok {
				t.Fatalf("%T", err)
			}
			for _, e := range evs {
				if e.Kind == fantasy.EventFinish {
					t.Fatal("finish before error")
				}
			}
		})
	}
}

func TestStreamUnknownEvents(t *testing.T) {
	src := &source{evs: []ev{evStart, {"futureEvent", `not json`}, {EventMessageStop, `{"stopReason":"guardrail_intervened"}`}}}
	evs, err := collect(t, &stream{model: "m"}, src)
	if err != nil {
		t.Fatal(err)
	}
	if r := accumulate(evs); r.Finish != fantasy.FinishContentFilter {
		t.Fatal(r.Finish)
	}
}

func TestFinishReason(t *testing.T) {
	for stop, want := range map[string]fantasy.FinishReason{
		"end_turn": fantasy.FinishStop, "stop_sequence": fantasy.FinishStop, "max_tokens": fantasy.FinishLength,
		"model_context_window_exceeded": fantasy.FinishLength, "tool_use": fantasy.FinishToolCalls,
		"content_filtered": fantasy.FinishContentFilter, "guardrail_intervened": fantasy.FinishContentFilter,
		"malformed_tool_use": fantasy.FinishUnknown, "": fantasy.FinishUnknown,
	} {
		if got := finishReason(stop); got != want {
			t.Errorf("%q: %v, want %v", stop, got, want)
		}
	}
}

// roundTrip answers every request with body.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonClient(status int, header http.Header, body string, got *[]*http.Request) *Client {
	return &Client{Transport: transport.Client{BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com", HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(b))
		if got != nil {
			*got = append(*got, r)
		}
		if header == nil {
			header = http.Header{"Content-Type": {"application/json"}}
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}}}
}

// TestNonStreaming replays a live /converse reply through the same events
// the stream emits.
func TestNonStreaming(t *testing.T) {
	const body = `{"metrics":{"latencyMs":420},"output":{"message":{"content":[{"reasoningContent":{"reasoningText":{"text":"Compute 17*3=51.","signature":"c2ln"}}},{"text":"51"},{"toolUse":{"toolUseId":"t1","name":"add","input":{"a":1}}}],"role":"assistant"}},"stopReason":"end_turn","usage":{"inputTokens":79,"outputTokens":19,"serverToolUsage":{},"totalTokens":98}}`
	var reqs []*http.Request
	c := jsonClient(200, nil, body, &reqs)
	r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "arn:aws:bedrock:us-east-1:1:inference-profile/us.x", Messages: []fantasy.Message{fantasy.User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if got := reqs[0].URL.EscapedPath(); got != "/model/arn%3Aaws%3Abedrock%3Aus-east-1%3A1%3Ainference-profile%2Fus.x/converse" {
		t.Fatalf("path %s", got)
	}
	ps := r.Message.Parts
	if len(ps) != 3 || ps[0].Reasoning.Text != "Compute 17*3=51." || string(ps[0].Reasoning.Signature) != "c2ln" || ps[1].Text != "51" || string(ps[2].ToolCall.Input) != `{"a":1}` {
		t.Fatalf("parts %+v", ps)
	}
	if r.Finish != fantasy.FinishStop || r.Usage.InputTokens != 79 || r.Usage.OutputTokens != 19 {
		t.Fatalf("%+v", r)
	}
}

func TestHTTPErrors(t *testing.T) {
	h := http.Header{"Content-Type": {"application/json"}, "X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/"}}
	c := jsonClient(400, h, `{"message":"The provided model identifier is invalid."}`, nil)
	_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "nope", Messages: []fantasy.Message{fantasy.User("hi")}})
	fe, ok := errors.AsType[*fantasy.Error](err)
	if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Code != "ValidationException" || fe.Message != "The provided model identifier is invalid." || fe.API != API {
		t.Fatalf("%#v", err)
	}
	// An Error hook replaces the built-in classification.
	c.Adapter.Error = func(se *transport.StatusError) error {
		return &fantasy.Error{Kind: fantasy.ErrNotFound, API: "hook"}
	}
	_, err = fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "nope", Messages: []fantasy.Message{fantasy.User("hi")}})
	if fantasy.KindOf(err) != fantasy.ErrNotFound {
		t.Fatal(err)
	}
	// A typed nil *fantasy.Error from the hook means the default, not a
	// nil error that would read as success.
	c.Adapter.Error = func(se *transport.StatusError) error {
		var fe *fantasy.Error
		return fe
	}
	_, err = fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "nope", Messages: []fantasy.Message{fantasy.User("hi")}})
	if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe == nil || fe.Kind != fantasy.ErrInvalidRequest || fe.API != API {
		t.Fatalf("typed nil from Error: %#v", err)
	}
	// Any other error becomes the Cause of the default classification.
	hookErr := errors.New("hook")
	c.Adapter.Error = func(se *transport.StatusError) error { return hookErr }
	_, err = fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "nope", Messages: []fantasy.Message{fantasy.User("hi")}})
	if !errors.Is(err, hookErr) || fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Fatalf("plain error from Error: %#v", err)
	}
	if _, err := fantasy.Generate(t.Context(), c, &fantasy.Request{}); fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Fatal("empty model accepted", err)
	}
}

func TestStreamingPathAndStop(t *testing.T) {
	var reqs []*http.Request
	c := jsonClient(200, http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, "", &reqs)
	c.Adapter.Events = func(*http.Response) sse.Source {
		return &source{evs: []ev{evStart, {EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"a"}}`},
			{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"b"}}`}}}
	}
	n := 0
	for range c.Stream(t.Context(), &fantasy.Request{Model: "us.amazon.nova-micro-v1:0", Messages: []fantasy.Message{fantasy.User("hi")}}) {
		if n++; n == 2 {
			break // breaking out must not panic or yield again
		}
	}
	if got := reqs[0].URL.EscapedPath(); got != "/model/us.amazon.nova-micro-v1%3A0/converse-stream" {
		t.Fatalf("path %s", got)
	}
}

func TestDecodeReplyTrailing(t *testing.T) {
	if _, err := decodeReply(strings.NewReader(`{"stopReason":"end_turn"} {}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
	r, err := decodeReply(strings.NewReader(`{"output":{"message":{"role":"assistant","content":[{"text":"a"},{"citationsContent":{"x":1}}]}},"trace":{"g":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Output.Message.Content[1].Extra["citationsContent"]) != `{"x":1}` || string(r.Extra["trace"]) != `{"g":1}` {
		t.Fatalf("%+v", r)
	}
}
