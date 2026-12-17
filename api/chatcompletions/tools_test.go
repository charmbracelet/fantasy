package chatcompletions

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

func TestFinishDecision(t *testing.T) {
	tests := []struct {
		finish         string
		calls, invalid int
		want           fantasy.FinishReason
		err            bool
	}{
		{"stop", 0, 0, fantasy.FinishStop, false},
		{"stop", 2, 0, fantasy.FinishToolCalls, false}, // Gemini
		{"stop", 2, 1, fantasy.FinishStop, false},
		{"tool_calls", 1, 1, fantasy.FinishToolCalls, false},
		{"length", 1, 1, fantasy.FinishLength, false},
		{"content_filter", 0, 0, fantasy.FinishContentFilter, false},
		{"insufficient_system_resource", 1, 0, fantasy.FinishUnknown, false},
		{"", 1, 0, fantasy.FinishToolCalls, false},
		{"", 1, 1, fantasy.FinishUnknown, true},
		{"", 0, 0, fantasy.FinishUnknown, true},
	}
	for _, tt := range tests {
		got, err := finishDecision(tt.finish, tt.calls, tt.invalid)
		if got != tt.want || (err != nil) != tt.err {
			t.Errorf("%q calls=%d invalid=%d: got %v %v", tt.finish, tt.calls, tt.invalid, got, err)
		}
		if err != nil && fantasy.KindOf(err) != fantasy.ErrTransient {
			t.Errorf("%q: kind %v", tt.finish, fantasy.KindOf(err))
		}
	}
}

func TestToolInputRoundTrip(t *testing.T) {
	tests := []struct {
		args, input, wire string
		invalid           bool
	}{
		{"", `{}`, `{}`, false},
		{"  \n", `{}`, `{}`, false},
		{`{"a":1}`, `{"a":1}`, `{"a":1}`, false},
		{`{"a":`, `"{\"a\":"`, `{"a":`, true},
		{`{"a":1}{"b":2}`, `"{\"a\":1}{\"b\":2}"`, `{"a":1}{"b":2}`, true},
		{`{"a":1,"a":2}`, `"{\"a\":1,\"a\":2}"`, `{"a":1,"a":2}`, true}, // duplicate names do not survive persistence
	}
	for _, tt := range tests {
		in, invalid := normalizeToolInput(tt.args)
		if string(in) != tt.input || invalid != tt.invalid {
			t.Errorf("%q: got %s %v", tt.args, in, invalid)
		}
		if got := wireArguments(&fantasy.ToolCall{Input: in, Invalid: invalid}); got != tt.wire {
			t.Errorf("%q: wire %q, want %q", tt.args, got, tt.wire)
		}
	}
}

func TestNameOnlyCallWithoutFinish(t *testing.T) {
	resp, items, err := collect(sseBody(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"x","function":{"name":"now"}}]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	checkContract(t, items)
	if resp.Finish != fantasy.FinishToolCalls || !equalCalls(calls(resp), []call{{"x", "now", `{}`, false}}) {
		t.Fatalf("got %v %v", resp.Finish, calls(resp))
	}
}

func TestReplayInvalidCall(t *testing.T) {
	in, invalid := normalizeToolInput(`{"path":"/a`)
	r, err := NewRequest(&fantasy.Request{Model: "m", Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
		fantasy.ToolCallPart(fantasy.ToolCall{ID: "c", Name: "view", Input: in, Invalid: invalid}),
	}}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Messages[0].ToolCalls[0].Function.Arguments; got != `{"path":"/a` {
		t.Fatalf("arguments %q", got)
	}
}

func TestReplayReasoningProducer(t *testing.T) {
	msg := func(producer string) []fantasy.Message {
		return []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "r", Producer: producer}}, fantasy.TextPart("t"),
		}}}
	}
	for producer, want := range map[string]bool{
		fantasy.ProducerOf(API, "m"):         true,
		fantasy.ProducerOf(API, "m") + "#k1": true,
		fantasy.ProducerOf(API, "m2"):        false,
		fantasy.ProducerOf("messages", "m"):  false,
		"":                                   false,
	} {
		r, _ := NewRequest(&fantasy.Request{Model: "m", Messages: msg(producer)}, nil)
		if got := r.Messages[0].ReasoningContent == "r"; got != want {
			t.Errorf("%q: replayed=%v", producer, got)
		}
		r, _ = NewRequest(&fantasy.Request{Model: "m", Messages: msg(producer)}, &Options{ReplayReasoning: true})
		if r.Messages[0].ReasoningContent != "r" {
			t.Errorf("%q: ReplayReasoning ignored", producer)
		}
	}
}

func TestPrepareErrors(t *testing.T) {
	quota := &fantasy.Error{Kind: fantasy.ErrQuota, API: "custom"}
	for _, tt := range []struct {
		err  error
		kind fantasy.ErrorKind
	}{{errors.New("no deployment for model"), fantasy.ErrInvalidRequest}, {quota, fantasy.ErrQuota}} {
		c := &Client{Client: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: &fixedRT{status: 200}}},
			Adapter: Adapter{Prepare: func(context.Context, *Request, http.Header) (string, error) { return "", tt.err }}}
		for ev, err := range c.Stream(t.Context(), &fantasy.Request{Model: "m"}) {
			if fantasy.KindOf(err) != tt.kind || ev != (fantasy.Event{}) || !errors.Is(err, tt.err) && err != tt.err {
				t.Errorf("got %+v %v", ev, err)
			}
			break
		}
	}
}

func TestAppendQuote(t *testing.T) {
	for _, s := range []string{"", "plain ascii text, long enough for words", "a\"b\\c\n\t\r\b\f\x00\x1f\x7f",
		"<html>&amp;</html>", "héllo wörld ☃ 𝄞", "bad \xff\xfe utf8 \xe2\x82", "\u2028\u2029", strings.Repeat("x", 15) + "\"" + strings.Repeat("y", 9)} {
		checkQuote(t, s)
	}
}

func checkQuote(t *testing.T, s string) {
	t.Helper()
	got := appendQuote(nil, s)
	want, _ := jsontext.AppendQuote(nil, s)
	if string(got) != string(want) {
		t.Fatalf("%q:\n got %s\nwant %s", s, got, want)
	}
}

func FuzzAppendQuote(f *testing.F) {
	f.Add("a\"b\\c\n\x00 \xff ☃ \u2028 " + strings.Repeat("clean run ", 3))
	f.Add(strings.Repeat("\x1f", 9))
	f.Fuzz(func(t *testing.T, s string) {
		checkQuote(t, s)
		if q := appendQuote(nil, s); !utf8.Valid(q) || !jsontext.Value(q).IsValid() {
			t.Fatalf("invalid output %q", q)
		}
	})
}
