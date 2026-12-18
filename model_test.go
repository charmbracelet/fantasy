package fantasy

import (
	"context"
	"encoding/json/v2"
	"errors"
	"iter"
	"reflect"
	"testing"
)

func stream(events ...Event) Model {
	return ModelFunc(func(context.Context, *Request) iter.Seq2[Event, error] {
		return func(yield func(Event, error) bool) {
			for _, e := range events {
				if !yield(e, nil) {
					return
				}
			}
		}
	})
}

func TestCollect(t *testing.T) {
	text := TextPart("hello")
	call := ToolCallPart(ToolCall{ID: "1", Name: "read", Input: []byte(`{"path":"a"}`)})
	m := stream(
		Event{Kind: EventStart, Info: &ResponseInfo{ID: "r1", Model: "m"}},
		Event{Kind: EventPartStart, Index: 0, Part: &Part{Kind: PartText}},
		Event{Kind: EventTextDelta, Index: 0, Delta: "hel"},
		Event{Kind: EventTextDelta, Index: 0, Delta: "lo"},
		Event{Kind: EventPartEnd, Index: 0, Part: &text},
		Event{Kind: EventUsage, Usage: &Usage{InputTokens: 10}},
		Event{Kind: EventPartStart, Index: 1, Part: &Part{Kind: PartToolCall, ToolCall: &ToolCall{ID: "1", Name: "read"}}},
		Event{Kind: EventPartEnd, Index: 1, Part: &call},
		Event{Kind: EventUsage, Usage: &Usage{OutputTokens: 5}},
		Event{Kind: EventFinish, Finish: FinishToolCalls},
	)
	r, err := Generate(t.Context(), m, &Request{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Text() != "hello" || r.Finish != FinishToolCalls || r.Info.ID != "r1" {
		t.Fatalf("%+v", r)
	}
	if r.Usage != (Usage{InputTokens: 10, OutputTokens: 5}) {
		t.Fatalf("usage %+v", r.Usage)
	}
	if calls := r.Message.ToolCalls(); len(calls) != 1 || calls[0].Name != "read" {
		t.Fatalf("calls %+v", calls)
	}
}

func TestCollectNoFinish(t *testing.T) {
	_, err := Collect(stream(Event{Kind: EventStart}).Stream(t.Context(), nil))
	if !errors.Is(err, ErrNoFinish) {
		t.Fatalf("got %v", err)
	}
}

func TestMessageJSONRoundTrip(t *testing.T) {
	in := []Message{
		User("hi"),
		{Role: RoleAssistant, Parts: []Part{
			{Kind: PartReasoning, Reasoning: &Reasoning{Text: "hmm", Signature: []byte{0, 0xff, 'x'}, Producer: "messages/claude"}},
			ToolCallPart(ToolCall{ID: "1", Name: "read", Input: []byte(`{"n":12345678901234567890}`)}),
		}},
		{Role: RoleTool, Parts: []Part{ToolResultPart(ToolResult{CallID: "1", Name: "read", Parts: []Part{TextPart("ok")}})}},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out []Message
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip changed:\n%s", b)
	}
}

func TestKindOf(t *testing.T) {
	err := error(&Error{Kind: ErrRateLimit})
	if KindOf(errors.Join(errors.New("x"), err)) != ErrRateLimit {
		t.Fatal("wrapped kind lost")
	}
	if KindOf(context.Canceled) != ErrCanceled {
		t.Fatal("canceled")
	}
}

func TestReasoningFrom(t *testing.T) {
	r := Reasoning{Producer: ProducerOf("messages", "claude-x") + "#acct2"}
	for _, tc := range []struct {
		api, model string
		want       bool
	}{
		{"messages", "claude-x", true},
		{"messages", "", true},
		{"messages", "claude-y", false},
		{"chatcompletions", "claude-x", false},
	} {
		if got := r.From(tc.api, tc.model); got != tc.want {
			t.Errorf("From(%q, %q) = %v", tc.api, tc.model, got)
		}
	}
	if (&Reasoning{}).From("messages", "") {
		t.Error("empty producer matched")
	}
}

func TestCollectOrdersPartsByIndex(t *testing.T) {
	a, b, c := TextPart("a"), TextPart("b"), TextPart("c")
	r, err := Collect(stream(
		Event{Kind: EventPartStart, Index: 0, Part: &Part{Kind: PartText}},
		Event{Kind: EventPartStart, Index: 1, Part: &Part{Kind: PartText}},
		Event{Kind: EventPartStart, Index: 2, Part: &Part{Kind: PartText}},
		Event{Kind: EventPartEnd, Index: 2, Part: &c},
		Event{Kind: EventPartEnd, Index: 0, Part: &a},
		Event{Kind: EventPartEnd, Index: 1, Part: &b},
		Event{Kind: EventFinish, Finish: FinishStop},
	).Stream(t.Context(), nil))
	if err != nil {
		t.Fatal(err)
	}
	if r.Text() != "abc" {
		t.Fatalf("parts out of order: %q", r.Text())
	}
}

func TestErrorString(t *testing.T) {
	for _, tc := range []struct {
		e    Error
		want string
	}{
		{Error{Kind: ErrRateLimit, API: "messages", Status: 429, Message: "slow"}, "messages: rate_limit (429): slow"},
		{Error{Kind: ErrTransient, API: "messages", Message: "reset"}, "messages: transient: reset"},
		{Error{Kind: ErrCanceled, Cause: context.Canceled}, "canceled: context canceled"},
		{Error{Kind: ErrAuth, Status: 401, Message: "no"}, "auth (401): no"},
		{Error{Kind: ErrOverloaded, API: "x"}, "x: overloaded"},
	} {
		if got := tc.e.Error(); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
