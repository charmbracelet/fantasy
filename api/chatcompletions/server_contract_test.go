package chatcompletions

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/servercodec"
)

// openPart, textEnd and reasoningEnd are the part events around a test's
// deltas, which the stream contract requires.
func openPart(index int, kind fantasy.PartKind) fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventPartStart, Index: index, Part: &fantasy.Part{Kind: kind}}
}

func textEnd(index int, text string) fantasy.Event {
	p := fantasy.TextPart(text)
	return fantasy.Event{Kind: fantasy.EventPartEnd, Index: index, Part: &p}
}

func reasoningEnd(index int, text string) fantasy.Event {
	return fantasy.Event{Kind: fantasy.EventPartEnd, Index: index, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: text}}}
}

func sendAll(t *testing.T, e *StreamEncoder, evs ...fantasy.Event) {
	t.Helper()
	for _, ev := range evs {
		if err := e.Event(ev); err != nil {
			t.Fatalf("%v event: %v", ev.Kind, err)
		}
	}
}

// TestServerStreamContract: an event that breaks the stream contract is
// refused without writing, stays refused, a finish included, and leaves Fail
// to end the reply.
func TestServerStreamContract(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
	sendAll(t, e, fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}}, openPart(0, fantasy.PartText))
	size := out.Len()
	broken := e.Event(openPart(0, fantasy.PartText))
	if fantasy.KindOf(broken) != fantasy.ErrInvalidRequest {
		t.Fatalf("second part start: %v", broken)
	}
	for _, ev := range []fantasy.Event{{Kind: fantasy.EventTextDelta, Delta: "x"}, textEnd(0, "x"), {Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}} {
		if err := e.Event(ev); !errors.Is(err, broken) {
			t.Errorf("%v event after the refusal: %v", ev.Kind, err)
		}
	}
	if out.Len() != size {
		t.Fatalf("a refused event wrote %q", out.String()[size:])
	}
	if err := e.Fail(broken); err != nil || !strings.Contains(out.String(), `"error":{`) || !strings.HasSuffix(out.String(), "data: [DONE]\n\n") {
		t.Fatalf("Fail: %v\n%s", err, out.String())
	}
	if err := e.Fail(broken); !errors.Is(err, servercodec.ErrStreamFailed) {
		t.Errorf("second Fail: %v", err)
	}
}

// TestServerStreamTextAtPartEnd: text and reasoning that only the part's end
// carries is written, and what deltas carried is not written again.
func TestServerStreamTextAtPartEnd(t *testing.T) {
	var out bytes.Buffer
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x"})
	sendAll(t, e, fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		openPart(0, fantasy.PartReasoning), reasoningEnd(0, "whole thought"),
		openPart(1, fantasy.PartText), fantasy.Event{Kind: fantasy.EventTextDelta, Index: 1, Delta: "bad \xff, h\xc3"}, textEnd(1, "bad \xff, hé there"),
		fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop})
	resp := collectServerEvents(t, serverEvents(t, out.Bytes(), true, "m"))
	if len(resp.Message.Parts) != 2 || resp.Message.Parts[0].Reasoning.Text != "whole thought" || resp.Text() != "bad \ufffd, hé there" {
		t.Errorf("read back %+v from\n%s", resp.Message, out.String())
	}
}

// TestServerFinishUnknown: a finish without an OpenAI name is not null, which
// a client reads as a stream cut short.
func TestServerFinishUnknown(t *testing.T) {
	text := fantasy.TextPart("hi")
	resp := &fantasy.Response{Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{text}}, Finish: fantasy.FinishUnknown}
	whole, err := EncodeResponse(resp, EncodeOptions{ID: "x", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	sendAll(t, NewStreamEncoder(&out, EncodeOptions{ID: "x"}), fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		openPart(0, fantasy.PartText), fantasy.Event{Kind: fantasy.EventTextDelta, Delta: "hi"}, textEnd(0, "hi"),
		fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishUnknown})
	for name, body := range map[string][]byte{"stream": out.Bytes(), "whole": whole} {
		if got := collectServerEvents(t, serverEvents(t, body, name == "stream", "m")); got.Finish != fantasy.FinishUnknown || got.Text() != "hi" {
			t.Errorf("%s: finish %v, text %q from\n%s", name, got.Finish, got.Text(), body)
		}
	}
}

// TestDecodeRequestFileParts: inline data is a File any API can take, sent
// back as the same part; a file this package cannot read stays as it came.
func TestDecodeRequestFileParts(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		want *fantasy.File // nil for a provider part
	}{
		"pdf":            {`{"file_data":"data:application/pdf;base64,YQ==","filename":"a.pdf"}`, &fantasy.File{Name: "a.pdf", MediaType: "application/pdf", Data: []byte("a")}},
		"named binary":   {`{"file_data":"data:application/zip;base64,YQ==","filename":"a.zip"}`, &fantasy.File{Name: "a.zip", MediaType: "application/zip", Data: []byte("a")}},
		"unnamed binary": {`{"file_data":"data:application/zip;base64,YQ=="}`, nil},
		"file id":        {`{"file_id":"file-1"}`, nil},
		"id and data":    {`{"file_data":"data:application/pdf;base64,YQ==","file_id":"file-1"}`, nil},
		"url":            {`{"file_data":"https://x/a.pdf","filename":"a.pdf"}`, nil},
		"not base64":     {`{"file_data":"data:application/pdf,a","filename":"a.pdf"}`, nil},
		"bad base64":     {`{"file_data":"data:application/pdf;base64,!","filename":"a.pdf"}`, nil},
		"unknown member": {`{"file_data":"data:application/pdf;base64,YQ==","filename":"a.pdf","x":"y"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			part := `{"type":"file","file":` + tc.file + `}`
			r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"user","content":[` + part + `]}]}`))
			if err != nil {
				t.Fatal(err)
			}
			if p := r.Messages[0].Parts[0]; tc.want == nil && p.Kind != fantasy.PartProvider || tc.want != nil && !reflect.DeepEqual(p.File, tc.want) {
				t.Errorf("decoded %+v, file %+v", p, p.File)
			}
			if got := string(encodeRequest(t, r)); !strings.Contains(got, part) {
				t.Errorf("sent back %s, want %s", got, part)
			}
		})
	}
	// Null members are absent ones, and media type parameters are no part of
	// what an API picks a shape by. Text has no file shape: it goes as text.
	r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":null,"file_data":"data:text/plain;charset=utf-8;base64,aGk=","filename":"a.txt"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if f := r.Messages[0].Parts[0].File; f == nil || f.MediaType != "text/plain" || f.Name != "a.txt" {
		t.Errorf("text file %+v", f)
	}
	if got := string(encodeRequest(t, r)); !strings.Contains(got, `{"type":"text","text":"hi"}`) {
		t.Errorf("sent back %s", got)
	}
}

// TestEmptyToolResult: a tool that returned nothing is a tool message with
// empty content, both ways; leaving content out is an invalid request.
func TestEmptyToolResult(t *testing.T) {
	const want = `{"role":"tool","content":"","tool_call_id":"c"}`
	for _, content := range []string{`""`, `[]`, `[{"type":"text","text":""}]`} {
		r, err := decodeReq([]byte(`{"model":"m","messages":[{"role":"tool","tool_call_id":"c","content":` + content + `}]}`))
		if err != nil {
			t.Errorf("content %s: %v", content, err)
			continue
		}
		if got := string(encodeRequest(t, r)); !strings.Contains(got, want) {
			t.Errorf("content %s sent back as %s", content, got)
		}
	}
	for name, parts := range map[string][]fantasy.Part{"no parts": nil, "empty text": {fantasy.TextPart("")}} {
		r := &fantasy.Request{Model: "m", Messages: []fantasy.Message{{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: "c", Parts: parts})}}}}
		if got := string(encodeRequest(t, r)); !strings.Contains(got, want) {
			t.Errorf("%s sent as %s", name, got)
		}
	}
}

// TestStreamReusedToolIndex: a server that sends every call at one index opens
// each with its own id and name. A repeated or missing one of the two
// continues the call.
func TestStreamReusedToolIndex(t *testing.T) {
	delta := func(call string) string {
		return `{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[` + call + `]}}]}`
	}
	resp, _, err := collect(sseBody(
		delta(`{"index":0,"id":"a","function":{"name":"f","arguments":"{"}}`),
		delta(`{"index":0,"id":"a","function":{"name":"f","arguments":"}"}}`),
		delta(`{"index":0,"id":"b","function":{"name":"f","arguments":"{\"x\":"}}`),
		delta(`{"index":0,"id":"other","function":{"arguments":"1"}}`),
		delta(`{"index":0,"function":{"name":"f","arguments":"}"}}`),
		`{"id":"x","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, `[DONE]`))
	if err != nil {
		t.Fatal(err)
	}
	calls := resp.Message.ToolCalls()
	if len(calls) != 2 || calls[0].ID != "a" || string(calls[0].Input) != `{}` || calls[1].ID != "b" || string(calls[1].Input) != `{"x":1}` || calls[0].Invalid || calls[1].Invalid {
		t.Errorf("calls %+v", calls)
	}
}
