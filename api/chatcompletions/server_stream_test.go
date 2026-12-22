package chatcompletions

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
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/transport"
)

func serverClient(body []byte, streamed bool) *Client {
	return &Client{Transport: transport.Client{BaseURL: "http://server.test/v1", HTTP: &http.Client{Transport: funcRT(func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		if streamed {
			h.Set("Content-Type", "text/event-stream")
		} else {
			h.Set("Content-Type", "application/json")
		}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}}}
}

func serverEvents(t *testing.T, body []byte, streamed bool, model string) []fantasy.Event {
	t.Helper()
	var out []fantasy.Event
	for ev, err := range serverClient(body, streamed).Stream(t.Context(), &fantasy.Request{Model: model}) {
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func serverReencode(t *testing.T, events []fantasy.Event, usage bool) ([]byte, []fantasy.Event) {
	t.Helper()
	var id string
	for _, ev := range events {
		if ev.Kind == fantasy.EventStart && ev.Info != nil {
			id = ev.Info.ID
		}
	}
	mode := UsageOmit
	if usage {
		mode = UsageTrailing
	}
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{Usage: mode, ID: id})
	for _, ev := range events {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.HasSuffix(out.String(), "data: [DONE]\n\n") {
		t.Fatalf("stream does not end in DONE: %q", out.String())
	}
	model := ""
	for _, ev := range events {
		if ev.Kind == fantasy.EventStart && ev.Info != nil {
			model = ev.Info.Model
		}
	}
	return out.Bytes(), serverEvents(t, out.Bytes(), true, model)
}

func TestServerStreamEvents(t *testing.T) {
	body := []byte(
		`data: {"id":"chatcmpl-x","model":"m","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"think"}}]}` + "\n\n" +
			`data: {"id":"chatcmpl-x","model":"m","choices":[{"index":0,"delta":{"content":"hel"}}]}` + "\n\n" +
			`data: {"id":"chatcmpl-x","model":"m","choices":[{"index":0,"delta":{"content":"lo","tool_calls":[{"index":0,"id":"call-a","type":"function","function":{"name":"one","arguments":"{\"x\":"}}]}}]}` + "\n\n" +
			`data: {"id":"chatcmpl-x","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call-b","type":"function","function":{"name":"two","arguments":"{\"y\":"}},{"index":0,"function":{"arguments":"1}"}},{"index":1,"function":{"arguments":"2}"}}]}}]}` + "\n\n" +
			`data: {"id":"chatcmpl-x","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":null}` + "\n\n" +
			`data: {"id":"chatcmpl-x","model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}` + "\n\n" +
			`data: [DONE]` + "\n\n")
	events := serverEvents(t, body, true, "m")
	_, again := serverReencode(t, events, true)
	checkServerResponses(t, collectServerEvents(t, events), collectServerEvents(t, again))
}

func TestServerStreamInvalidToolCall(t *testing.T) {
	body := []byte(`data: {"id":"x","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"bad","type":"function","function":{"name":"f","arguments":"{\"x\":"}}]}}]}` + "\n\n" +
		`data: {"id":"x","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}` + "\n\ndata: [DONE]\n\n")
	events := serverEvents(t, body, true, "m")
	encoded, again := serverReencode(t, events, true)
	if !bytes.Contains(encoded, []byte(`"arguments":"{\"x\":"`)) {
		t.Fatalf("partial arguments missing: %s", encoded)
	}
	got := collectServerEvents(t, again)
	if got.Finish != fantasy.FinishLength || len(got.Message.ToolCalls()) != 1 || !got.Message.ToolCalls()[0].Invalid || string(got.Message.ToolCalls()[0].Input) != `"{\"x\":"` {
		t.Fatalf("invalid call did not survive: %+v", got)
	}
}

func TestServerStreamReasoningOnlyAndEmptyContent(t *testing.T) {
	for _, body := range []string{
		"data: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\"only\"}}]}\n\ndata: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
		"data: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\ndata: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
		"data: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\\ud83d\"}}]}\n\ndata: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"\\ude00\"}}]}\n\ndata: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
	} {
		events := serverEvents(t, []byte(body), true, "m")
		_, again := serverReencode(t, events, false)
		checkServerResponses(t, collectServerEvents(t, events), collectServerEvents(t, again))
	}
}

func collectServerEvents(t *testing.T, events []fantasy.Event) *fantasy.Response {
	t.Helper()
	var a fantasy.Accumulator
	for _, ev := range events {
		a.Add(ev)
	}
	if !a.Finished() {
		t.Fatal("no finish")
	}
	return a.Response()
}

func checkServerResponses(t *testing.T, want, got *fantasy.Response) {
	t.Helper()
	if want.Finish != got.Finish || want.Usage != got.Usage {
		t.Errorf("finish/usage: got %v %+v, want %v %+v", got.Finish, got.Usage, want.Finish, want.Usage)
	}
	if got.Text() != want.Text() {
		t.Errorf("text got %q, want %q", got.Text(), want.Text())
	}
	reasoning := func(r *fantasy.Response) string {
		var out strings.Builder
		for _, p := range r.Message.Parts {
			if p.Kind == fantasy.PartReasoning {
				out.WriteString(p.Reasoning.Text)
			}
		}
		return out.String()
	}
	if reasoning(got) != reasoning(want) {
		t.Errorf("reasoning got %q, want %q", reasoning(got), reasoning(want))
	}
	a, b := want.Message.ToolCalls(), got.Message.ToolCalls()
	if len(a) != len(b) {
		t.Fatalf("tool calls got %d, want %d", len(b), len(a))
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Name != b[i].Name || a[i].Invalid != b[i].Invalid || !sameJSON(string(a[i].Input), string(b[i].Input)) {
			t.Errorf("call %d got %+v, want %+v", i, b[i], a[i])
		}
	}
}

func TestServerNonStreamResponse(t *testing.T) {
	body := []byte(`{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"a","reasoning_content":"r","tool_calls":[{"id":"one","type":"function","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`)
	events := serverEvents(t, body, false, "m")
	resp := collectServerEvents(t, events)
	encoded, err := EncodeResponse(resp, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := fantasy.Collect(serverClient(encoded, false).Stream(context.Background(), &fantasy.Request{Model: "m"}))
	if err != nil {
		t.Fatal(err)
	}
	checkServerResponses(t, resp, got)
}

func TestServerStreamDuplicateCallIDs(t *testing.T) {
	// Two parallel calls sharing one server ID stay separate because wire
	// tool indexes are dense per fantasy part index.
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"a", "b"} {
		call := &fantasy.ToolCall{ID: "c", Name: name, Input: jsontext.Value("{}")}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: i, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: call}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: call}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls}); err != nil {
		t.Fatal(err)
	}
	got := collectServerEvents(t, serverEvents(t, out.Bytes(), true, "m"))
	calls := got.Message.ToolCalls()
	if len(calls) != 2 || calls[0].Name != "a" || calls[1].Name != "b" || calls[0].ID != "c" || calls[1].ID != "c" {
		t.Fatalf("duplicate ids merged or lost: %+v", calls)
	}
}

func TestServerStreamFail(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Fail(&fantasy.Error{Kind: fantasy.ErrRateLimit, Message: "slow down", Param: "model", Code: "rate_limit_exceeded"}); err != nil {
		t.Fatal(err)
	}
	stream := serverClient(out.Bytes(), true).Stream(t.Context(), &fantasy.Request{Model: "m"})
	n := 0
	for range stream {
		n++
	}
	// Events are checked directly because Collect quite properly returns
	// the mid-stream failure instead of a completed response.
	stream = serverClient(out.Bytes(), true).Stream(t.Context(), &fantasy.Request{Model: "m"})
	for _, err := range stream {
		if err != nil && fantasy.KindOf(err) != fantasy.ErrRateLimit {
			t.Fatalf("error kind %v: %v", fantasy.KindOf(err), err)
		}
	}
}

func TestServerStreamToolInputAtPartEnd(t *testing.T) {
	runTool := func(t *testing.T, events []fantasy.Event) *fantasy.Response {
		t.Helper()
		var out bytes.Buffer
		e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
		for _, ev := range events {
			if err := e.Event(ev); err != nil {
				t.Fatal(err)
			}
		}
		return collectServerEvents(t, serverEvents(t, out.Bytes(), true, "m"))
	}
	full := &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f", Input: jsontext.Value(`{"x":1}`)}}
	start := fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: full}
	end := fantasy.Event{Kind: fantasy.EventPartEnd, Index: 0, Part: full}
	finish := fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls}

	// PartEnd carries the whole input; no argument delta was streamed.
	resp := runTool(t, []fantasy.Event{start, end, finish})
	calls := resp.Message.ToolCalls()
	if len(calls) != 1 || calls[0].Invalid || string(calls[0].Input) != `{"x":1}` {
		t.Fatalf("no-delta call: %+v", calls)
	}
	// PartEnd completes a partially streamed argument string.
	resp = runTool(t, []fantasy.Event{
		start,
		{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: `{"x":`},
		end, finish,
	})
	calls = resp.Message.ToolCalls()
	if len(calls) != 1 || calls[0].Invalid || string(calls[0].Input) != `{"x":1}` {
		t.Fatalf("partial call: %+v", calls)
	}
}

func TestServerStreamSplitUTF8(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []fantasy.Event{
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "\xf0\x9f"},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "\x98\x80"},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "\xe4\xb8"},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "\xad"},
		{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: "\xf0\x9f"},
		{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: "\x98\x80"},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	} {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(out.String(), "\\ufffd") {
		t.Fatalf("split rune became U+FFFD: %s", out.String())
	}
	resp := collectServerEvents(t, serverEvents(t, out.Bytes(), true, "m"))
	if resp.Text() != "\U0001F600中" {
		t.Fatalf("text %q", resp.Text())
	}
	var reasoning strings.Builder
	for _, p := range resp.Message.Parts {
		if p.Kind == fantasy.PartReasoning {
			reasoning.WriteString(p.Reasoning.Text)
		}
	}
	if reasoning.String() != "\U0001F600" {
		t.Fatalf("reasoning %q", reasoning.String())
	}
}

func TestServerStreamFailedSticky(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "partial"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Fail(&fantasy.Error{Kind: fantasy.ErrTransient, Message: "boom"}); err != nil {
		t.Fatal(err)
	}
	afterFail := out.String()
	if !strings.HasSuffix(afterFail, "data: [DONE]\n\n") {
		t.Fatalf("Fail did not end the stream: %q", afterFail)
	}
	for _, call := range []func() error{
		func() error { return e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "late"}) },
		func() error { return e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}) },
		func() error {
			return e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}})
		},
		func() error { return e.Fail(errors.New("again")) },
	} {
		if err := call(); !errors.Is(err, servercodec.ErrStreamFailed) {
			t.Fatalf("call after Fail = %v, want ErrStreamFailed", err)
		}
	}
	if out.String() != afterFail {
		t.Fatalf("writes after Fail:\n%s", out.String())
	}
}

func encodeToolStream(t *testing.T, deltas []string, call *fantasy.ToolCall, finish fantasy.FinishReason) (string, []byte) {
	t.Helper()
	start := &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f"}}
	end := &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: call}
	evs := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: start},
	}
	for _, d := range deltas {
		evs = append(evs, fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: d})
	}
	evs = append(evs, fantasy.Event{Kind: fantasy.EventPartEnd, Index: 0, Part: end})
	evs = append(evs, fantasy.Event{Kind: fantasy.EventFinish, Finish: finish})
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
	for _, ev := range evs {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	return out.String(), out.Bytes()
}

func serverToolDeltaText(t *testing.T, body []byte) string {
	t.Helper()
	var b strings.Builder
	for ev, err := range serverClient(body, true).Stream(t.Context(), &fantasy.Request{Model: "m"}) {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == fantasy.EventToolInputDelta {
			b.WriteString(ev.Delta)
		}
	}
	return b.String()
}

func TestServerStreamToolInputSplitUTF8(t *testing.T) {
	const full = `{"a":"hi😀there"}`
	for _, tc := range []struct {
		name   string
		deltas []string
	}{
		{"three deltas split rune", []string{`{"a":"hi`, "\xf0\x9f", "\x98\x80there\"}"}},
		{"final delta closes rune", []string{"{\"a\":\"hi\xf0\x9f", "\x98\x80there\"}"}},
		{"final delta closes json only", []string{`{"a":"hi😀there`, `"}`}},
		{"part end closes rune", []string{`{"a":"hi`, "\xf0\x9f"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, invalid := normalizeToolInput(full, false)
			if invalid {
				t.Fatal("test input is not valid JSON")
			}
			out, body := encodeToolStream(t, tc.deltas, &fantasy.ToolCall{ID: "c", Name: "f", Input: in}, fantasy.FinishToolCalls)
			if strings.Contains(out, "\ufffd") {
				t.Fatalf("split rune became U+FFFD:\n%s", out)
			}
			if got := serverToolDeltaText(t, body); got != full {
				t.Fatalf("wire arguments = %q, want %q", got, full)
			}
			calls := collectServerEvents(t, serverEvents(t, body, true, "m")).Message.ToolCalls()
			if len(calls) != 1 || calls[0].Invalid || string(calls[0].Input) != full {
				t.Fatalf("decoded call = %+v, want valid input %q", calls, full)
			}
		})
	}
}

func TestServerStreamLifecycle(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	// A second Start writes nothing: the assistant role is written once.
	afterStart := out.String()
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatalf("second Start: %v", err)
	}
	if out.String() != afterStart || strings.Count(afterStart, `"role":"assistant"`) != 1 {
		t.Fatalf("second Start wrote:\n%s", out.String())
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "hel"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	finished := out.String()
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); !errors.Is(err, servercodec.ErrStreamFinished) {
		t.Fatalf("second Finish = %v, want ErrStreamFinished", err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "lo"}); !errors.Is(err, servercodec.ErrStreamFinished) {
		t.Fatalf("Event after Finish = %v, want ErrStreamFinished", err)
	}
	if out.String() != finished {
		t.Fatalf("writes after Finish:\n%s", out.String())
	}
}

// TestServerStreamInterleavedSplitUTF8: two parts stream at once, each with
// a rune cut across two of its deltas. Each part carries its own tail, so
// the interleaving completes both runes: one part's held bytes are neither
// clobbered nor flushed as U+FFFD by the other part's delta.
func TestServerStreamInterleavedSplitUTF8(t *testing.T) {
	const emoji = "😀" // F0 9F 98 80
	const euro = "€"  // E2 82 AC
	t.Run("text and reasoning", func(t *testing.T) {
		var out bytes.Buffer
		e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
		if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
			t.Fatal(err)
		}
		for _, ev := range []fantasy.Event{
			{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x" + emoji[:2]},
			{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: "y" + euro[:1]},
			{Kind: fantasy.EventTextDelta, Index: 0, Delta: emoji[2:]},
			{Kind: fantasy.EventReasoningDelta, Index: 1, Delta: euro[1:]},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		} {
			if err := e.Event(ev); err != nil {
				t.Fatal(err)
			}
		}
		wire := out.String()
		if strings.Contains(wire, "\ufffd") || strings.Contains(wire, "\uFFFD") {
			t.Fatalf("an interleaved split rune was replaced:\n%s", wire)
		}
		resp := collectServerEvents(t, serverEvents(t, out.Bytes(), true, "m"))
		if resp.Text() != "x"+emoji {
			t.Fatalf("text %q, want %q", resp.Text(), "x"+emoji)
		}
		var reasoning strings.Builder
		for _, p := range resp.Message.Parts {
			if p.Kind == fantasy.PartReasoning {
				reasoning.WriteString(p.Reasoning.Text)
			}
		}
		if reasoning.String() != "y"+euro {
			t.Fatalf("reasoning %q, want %q", reasoning.String(), "y"+euro)
		}
	})
	t.Run("tool calls", func(t *testing.T) {
		call := func(id string) *fantasy.Part {
			return &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: "f"}}
		}
		full := func(id, in string) *fantasy.Part {
			return &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: "f", Input: jsontext.Value(in)}}
		}
		var out bytes.Buffer
		e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
		if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
			t.Fatal(err)
		}
		for _, ev := range []fantasy.Event{
			{Kind: fantasy.EventPartStart, Index: 0, Part: call("a")},
			{Kind: fantasy.EventPartStart, Index: 1, Part: call("b")},
			{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: `{"v":"x` + emoji[:2]},
			{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `{"v":"y` + euro[:1]},
			{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: emoji[2:] + `"}`},
			{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: euro[1:] + `"}`},
			{Kind: fantasy.EventPartEnd, Index: 0, Part: full("a", `{"v":"x`+emoji+`"}`)},
			{Kind: fantasy.EventPartEnd, Index: 1, Part: full("b", `{"v":"y`+euro+`"}`)},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
		} {
			if err := e.Event(ev); err != nil {
				t.Fatal(err)
			}
		}
		wire := out.String()
		if strings.Contains(wire, "\ufffd") || strings.Contains(wire, "\uFFFD") {
			t.Fatalf("an interleaved split rune was replaced:\n%s", wire)
		}
		calls := collectServerEvents(t, serverEvents(t, out.Bytes(), true, "m")).Message.ToolCalls()
		if len(calls) != 2 || string(calls[0].Input) != `{"v":"x`+emoji+`"}` || string(calls[1].Input) != `{"v":"y`+euro+`"}` {
			t.Fatalf("calls %+v", calls)
		}
	})
}

func TestServerStreamCreated(t *testing.T) {
	run := func(t *testing.T, opts EncodeOptions) []int64 {
		t.Helper()
		var out bytes.Buffer
		e := NewStreamEncoder(&out, opts)
		if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "hi"}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
			t.Fatal(err)
		}
		var created []int64
		for _, ev := range strings.Split(out.String(), "\n\n") {
			data, ok := strings.CutPrefix(ev, "data: ")
			if !ok || data == "[DONE]" {
				continue
			}
			var chunk struct {
				Created *int64 `json:"created"`
			}
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				t.Fatalf("chunk %q: %v", data, err)
			}
			if chunk.Created == nil {
				t.Fatalf("chunk missing created: %s", data)
			}
			created = append(created, *chunk.Created)
		}
		if len(created) < 3 {
			t.Fatalf("got %d chunks, want at least start, delta and finish", len(created))
		}
		return created
	}

	stamped := run(t, EncodeOptions{ID: "x", Usage: UsageTrailing})
	for _, c := range stamped[1:] {
		if stamped[0] <= 0 {
			t.Fatalf("created = %d, want > 0", stamped[0])
		}
		if c != stamped[0] {
			t.Fatalf("created changed across chunks: %v", stamped)
		}
	}
	explicit := run(t, EncodeOptions{ID: "x", Usage: UsageTrailing, Created: 1700000000})
	for _, c := range explicit {
		if c != 1700000000 {
			t.Fatalf("created = %d, want the explicit 1700000000 (%v)", c, explicit)
		}
	}
}

func TestServerStreamUsageExtra(t *testing.T) {
	var out bytes.Buffer
	extra := map[string]jsontext.Value{
		"cost":      jsontext.Value(`{"usd":0.01,"hypercredits":2}`),
		"remaining": jsontext.Value(`{"hypercredits":100}`),
	}
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x", Usage: UsageTrailing, Created: 1700000000, UsageExtra: usageExtra(extra)})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 3, OutputTokens: 4, CostUSD: 0.01}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	var usageChunk []byte
	for _, ev := range strings.Split(out.String(), "\n\n") {
		if data, ok := strings.CutPrefix(ev, "data: "); ok && strings.Contains(data, `"usage"`) {
			usageChunk = []byte(data)
		}
	}
	if usageChunk == nil {
		t.Fatalf("no usage chunk in:\n%s", out.String())
	}
	if !jsontext.Value(usageChunk).IsValid() {
		t.Fatalf("invalid JSON (duplicate member?): %s", usageChunk)
	}
	if n := bytes.Count(usageChunk, []byte(`"cost"`)); n != 1 {
		t.Fatalf("cost written %d times: %s", n, usageChunk)
	}
	var chunk struct {
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal(usageChunk, &chunk); err != nil {
		t.Fatal(err)
	}
	cost, ok := chunk.Usage["cost"].(map[string]any)
	if !ok || cost["usd"] != 0.01 || cost["hypercredits"] != float64(2) {
		t.Fatalf("usage.cost = %#v", chunk.Usage["cost"])
	}
	remaining, ok := chunk.Usage["remaining"].(map[string]any)
	if !ok || remaining["hypercredits"] != float64(100) {
		t.Fatalf("usage.remaining = %#v", chunk.Usage["remaining"])
	}
}

// usageExtra is an EncodeOptions.UsageExtra that ignores the usage.
func usageExtra(m map[string]jsontext.Value) func(fantasy.Usage) map[string]jsontext.Value {
	return func(fantasy.Usage) map[string]jsontext.Value { return m }
}

// TestServerStreamUsageOnFinish: with UsageOnFinish the usage
// object (UsageExtra included) rides on the finish chunk and no trailing
// choices:[] chunk is written; with UsageTrailing it is on that chunk.
func TestServerStreamUsageOnFinish(t *testing.T) {
	extra := map[string]jsontext.Value{
		"cost":      jsontext.Value(`{"usd":0.01,"hypercredits":2}`),
		"remaining": jsontext.Value(`{"hypercredits":100}`),
	}
	encode := func(opts EncodeOptions) (chunks []string, wire []byte) {
		var out bytes.Buffer
		opts.ID = "x"
		e := NewStreamEncoder(&out, opts)
		if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "hi"}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 3, OutputTokens: 4, CostUSD: 0.01}}); err != nil {
			t.Fatal(err)
		}
		if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
			t.Fatal(err)
		}
		for _, frame := range strings.Split(out.String(), "\n\n") {
			if data, ok := strings.CutPrefix(frame, "data: "); ok && data != "[DONE]" {
				chunks = append(chunks, data)
			}
		}
		return chunks, out.Bytes()
	}
	// UsageOnFinish: usage is on the finish chunk, no trailing one.
	chunks, wire := encode(EncodeOptions{Usage: UsageOnFinish, UsageExtra: usageExtra(extra)})
	if !strings.HasSuffix(string(wire), "data: [DONE]\n\n") {
		t.Fatalf("stream does not end in DONE: %q", wire)
	}
	var finishChunk string
	usageChunks := 0
	for _, c := range chunks {
		if bytes.Contains([]byte(c), []byte(`"usage"`)) {
			usageChunks++
		}
		if bytes.Contains([]byte(c), []byte(`"finish_reason":"stop"`)) {
			finishChunk = c
		}
		if bytes.Contains([]byte(c), []byte(`"choices":[]`)) {
			t.Errorf("trailing empty-choices chunk written:\n%s", c)
		}
	}
	if finishChunk == "" {
		t.Fatalf("no finish chunk in:\n%s", wire)
	}
	if usageChunks != 1 || !bytes.Contains([]byte(finishChunk), []byte(`"usage"`)) {
		t.Fatalf("usage not on the finish chunk (usage chunks %d):\n%s", usageChunks, wire)
	}
	if !jsontext.Value(finishChunk).IsValid() {
		t.Fatalf("invalid JSON (duplicate member?): %s", finishChunk)
	}
	var chunk struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal([]byte(finishChunk), &chunk); err != nil {
		t.Fatal(err)
	}
	if len(chunk.Choices) != 1 || chunk.Choices[0].FinishReason != "stop" {
		t.Fatalf("finish chunk choices = %+v", chunk.Choices)
	}
	if chunk.Usage["prompt_tokens"] != float64(3) || chunk.Usage["completion_tokens"] != float64(4) || chunk.Usage["total_tokens"] != float64(7) {
		t.Fatalf("usage counts = %#v", chunk.Usage)
	}
	if cost, ok := chunk.Usage["cost"].(map[string]any); !ok || cost["usd"] != 0.01 || cost["hypercredits"] != float64(2) {
		t.Fatalf("usage.cost = %#v", chunk.Usage["cost"])
	}
	if remaining, ok := chunk.Usage["remaining"].(map[string]any); !ok || remaining["hypercredits"] != float64(100) {
		t.Fatalf("usage.remaining = %#v", chunk.Usage["remaining"])
	}
	// The client reads the usage off the finish chunk.
	if r := collectServerEvents(t, serverEvents(t, wire, true, "m")); r.Usage.InputTokens != 3 || r.Usage.OutputTokens != 4 {
		t.Fatalf("client read usage %+v", r.Usage)
	}
	// UsageTrailing writes the standard trailing choices:[] usage chunk.
	chunks, wire = encode(EncodeOptions{Usage: UsageTrailing, UsageExtra: usageExtra(extra)})
	if len(chunks) != 4 {
		t.Fatalf("chunks = %d, want 4 (role, delta, finish, usage):\n%s", len(chunks), wire)
	}
	if bytes.Contains([]byte(chunks[2]), []byte(`"usage"`)) || !bytes.Contains([]byte(chunks[3]), []byte(`"choices":[]`)) || !bytes.Contains([]byte(chunks[3]), []byte(`"usage"`)) {
		t.Fatalf("wanted usage on the trailing empty-choices chunk:\n%s", wire)
	}
}

// TestServerStreamKeepaliveBeforeStart: a keepalive before Start (the
// initial assistant-role delta) writes nothing, so a gateway can still fail
// over before its first chunk; once Start has run it is written as an SSE
// comment.
func TestServerStreamKeepaliveBeforeStart(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("keepalive before Start wrote:\n%s", out.String())
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	before := out.Len()
	if err := e.Event(fantasy.Event{Kind: fantasy.EventKeepalive}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String()[before:], ": keepalive") {
		t.Fatalf("keepalive after Start not written:\n%s", out.String()[before:])
	}
}

// TestServerStreamModelOverrideAndUsageExtra: Model replaces the
// upstream model of Start's info on every chunk; UsageExtra computes
// the usage object's extra members from the final usage at the finish.
func TestServerStreamModelOverrideAndUsageExtra(t *testing.T) {
	var out bytes.Buffer
	var got fantasy.Usage
	e := NewStreamEncoder(&out, EncodeOptions{
		ID:    "x",
		Model: "gateway-model",
		Usage: UsageTrailing,
		UsageExtra: func(u fantasy.Usage) map[string]jsontext.Value {
			got = u
			return map[string]jsontext.Value{
				"cost":      jsontext.Value(`{"usd":0.02}`),
				"remaining": jsontext.Value(`{"hypercredits":99}`),
			}
		},
	})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "upstream-secret"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventUsage, Usage: &fantasy.Usage{InputTokens: 3, OutputTokens: 4, CostUSD: 0.02}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	wire := out.String()
	if bytes.Contains([]byte(wire), []byte("upstream-secret")) {
		t.Errorf("upstream model name leaked:\n%s", wire)
	}
	if n := bytes.Count([]byte(wire), []byte(`"model":"gateway-model"`)); n != 4 {
		t.Errorf(`"model":"gateway-model" on %d chunks, want 4 (role, delta, finish, usage):
%s`, n, wire)
	}
	if got.InputTokens != 3 || got.OutputTokens != 4 || got.CostUSD != 0.02 {
		t.Errorf("UsageExtra got %+v, want the final merged usage", got)
	}
	if !bytes.Contains([]byte(wire), []byte(`"cost":{"usd":0.02}`)) || !bytes.Contains([]byte(wire), []byte(`"remaining":{"hypercredits":99}`)) {
		t.Errorf("UsageExtra members missing from the usage chunk:\n%s", wire)
	}
}
