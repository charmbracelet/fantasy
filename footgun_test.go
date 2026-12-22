package fantasy

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
)

// optsA and optsB are two Option types, as each api package has one.
type optsA struct{ n int }

func (*optsA) API() string { return "a" }

type optsB struct{ n int }

func (*optsB) API() string { return "b" }

func TestCloneDeep(t *testing.T) {
	cache := &CacheHint{TTL: time.Minute}
	r := &Request{
		Model:  "m",
		System: []Part{{Kind: PartReasoning, Reasoning: &Reasoning{Text: "sys", Signature: []byte("sys-sig")}, Cache: cache}},
		Messages: []Message{{Role: RoleAssistant, Parts: []Part{
			{Kind: PartReasoning, Reasoning: &Reasoning{Text: "think", Signature: []byte("sig"), Encrypted: []byte("enc")}},
			{Kind: PartFile, File: &File{MediaType: "image/png", Data: []byte("png")}},
			{Kind: PartToolCall, ToolCall: &ToolCall{ID: "1", Name: "t", Input: jsontext.Value(`{"a":1}`)}},
			{Kind: PartToolResult, ToolResult: &ToolResult{CallID: "1", Name: "t", Parts: []Part{
				{Kind: PartFile, File: &File{MediaType: "text/plain", Data: []byte("res")}},
			}}},
			{Kind: PartProvider, Provider: &ProviderBlock{Producer: "p:m", Type: "web", Data: jsontext.Value(`[1]`)}},
		}}},
		Tools: []ToolSpec{{
			Name:   "t",
			Schema: jsontext.Value(`{"type":"object"}`),
			Extra:  map[string]jsontext.Value{"e": jsontext.Value(`[9]`)},
			Cache:  &CacheHint{TTL: time.Hour},
		}},
		MaxTokens: 10,
		Stop:      []string{"x"},
		Header:    http.Header{"X-A": {"1"}},
		Extra:     map[string]jsontext.Value{"k": jsontext.Value(`[7]`)},
		Output:    &OutputSchema{Name: "o", Schema: jsontext.Value(`{"type":"object"}`)},
	}
	opts := &optsA{n: 1}
	r.Options = []Option{opts}
	if c := r.Clone(); !reflect.DeepEqual(c, r) {
		t.Fatalf("clone differs: %+v", c)
	}
	c := r.Clone()
	c.System[0].Reasoning.Text = "changed"
	c.System[0].Cache.TTL = time.Second
	c.Messages[0].Parts[0].Reasoning.Signature[0] = 'X'
	c.Messages[0].Parts[0].Reasoning.Encrypted[0] = 'X'
	c.Messages[0].Parts[1].File.Data[0] = 'X'
	c.Messages[0].Parts[2].ToolCall.Input[0] = 'X'
	c.Messages[0].Parts[3].ToolResult.Parts[0].File.Data[0] = 'X'
	c.Messages[0].Parts[4].Provider.Data[0] = 'X'
	c.Tools[0].Schema[0] = 'X'
	c.Tools[0].Extra["e"][0] = 'X'
	c.Tools[0].Cache.TTL = time.Second
	c.Extra["k"][0] = 'X'
	c.Output.Schema[0] = 'X'
	c.Stop[0] = "changed"
	c.Header.Set("X-A", "2")
	c.Options[0].(*optsA).n = 2 // documented: Options are shared

	p := r.Messages[0].Parts
	if r.System[0].Reasoning.Text != "sys" || string(r.System[0].Reasoning.Signature) != "sys-sig" || r.System[0].Cache.TTL != time.Minute {
		t.Errorf("system mutated: %+v", r.System[0])
	}
	if string(p[0].Reasoning.Signature) != "sig" || string(p[0].Reasoning.Encrypted) != "enc" {
		t.Errorf("reasoning mutated: %+v", p[0].Reasoning)
	}
	if string(p[1].File.Data) != "png" || string(p[2].ToolCall.Input) != `{"a":1}` {
		t.Errorf("file or call mutated: %q %q", p[1].File.Data, p[2].ToolCall.Input)
	}
	if string(p[3].ToolResult.Parts[0].File.Data) != "res" || string(p[4].Provider.Data) != `[1]` {
		t.Errorf("result or provider mutated: %q %q", p[3].ToolResult.Parts[0].File.Data, p[4].Provider.Data)
	}
	if string(r.Tools[0].Schema) != `{"type":"object"}` || string(r.Tools[0].Extra["e"]) != `[9]` || r.Tools[0].Cache.TTL != time.Hour {
		t.Errorf("tool mutated: %+v", r.Tools[0])
	}
	if string(r.Extra["k"]) != `[7]` || string(r.Output.Schema) != `{"type":"object"}` || r.Stop[0] != "x" || r.Header.Get("X-A") != "1" {
		t.Errorf("request fields mutated: extra %s output %s stop %q header %q", r.Extra["k"], r.Output.Schema, r.Stop, r.Header.Get("X-A"))
	}
	if opts.n != 2 {
		t.Error("Options should be shared, not copied")
	}
	// Nil and empty slices stay nil and empty.
	if c := (&Request{Messages: []Message{}}).Clone(); c.Messages == nil || len(c.Messages) != 0 {
		t.Errorf("empty messages: %#v", c.Messages)
	}
	if c := (&Request{}).Clone(); c.Messages != nil || c.Tools != nil || c.System != nil {
		t.Errorf("nil slices became non-nil: %#v", c)
	}
}

func TestSetOption(t *testing.T) {
	r := &Request{}
	a := &optsA{n: 1}
	r.SetOption(a)
	if o, ok := OptionFor[*optsA](r); !ok || o != a {
		t.Fatalf("set option not found: %v %v", o, ok)
	}
	b := &optsA{n: 2}
	r.SetOption(b)
	if o, ok := OptionFor[*optsA](r); !ok || o != b || len(r.Options) != 1 {
		t.Fatalf("second option not replaced: %v %v, %d options", o, ok, len(r.Options))
	}
	// Another type is added, and the first keeps its place.
	c := &optsB{n: 3}
	r.SetOption(c)
	if len(r.Options) != 2 || r.Options[0] != Option(b) || r.Options[1] != Option(c) {
		t.Fatalf("options %v", r.Options)
	}
	// Duplicates left by appending are collapsed on replace.
	r.Options = []Option{b, &optsA{n: 9}}
	r.SetOption(&optsA{n: 4})
	if len(r.Options) != 1 {
		t.Fatalf("duplicate options: %v", r.Options)
	}
	r.SetOption(nil)
	if len(r.Options) != 1 {
		t.Fatalf("nil option added: %v", r.Options)
	}
}

func TestOptionForSkipsNil(t *testing.T) {
	var nilA *optsA
	a := &optsA{n: 3}
	r := &Request{Options: []Option{nilA, a}}
	if o, ok := OptionFor[*optsA](r); !ok || o != a {
		t.Fatalf("typed nil option: %v %v", o, ok)
	}
	r = &Request{Options: []Option{nilA}}
	if o, ok := OptionFor[*optsA](r); ok || o != nil {
		t.Fatalf("only typed nil: %v %v", o, ok)
	}
	if o, ok := OptionFor[*optsB](r); ok || o != nil {
		t.Fatalf("missing option: %v %v", o, ok)
	}
}

func TestKindOfWrapped(t *testing.T) {
	inner := &Error{Kind: ErrRateLimit, RetryAfter: time.Second}
	outer := &Error{Kind: ErrUnknown, Message: "wrapped", Cause: inner}
	if KindOf(outer) != ErrRateLimit {
		t.Fatalf("outer unknown hides inner: %v", KindOf(outer))
	}
	if KindOf(fmt.Errorf("mw: %w", outer)) != ErrRateLimit {
		t.Fatalf("fmt wrapper: %v", KindOf(fmt.Errorf("mw: %w", outer)))
	}
	deep := &Error{Kind: ErrUnknown, Cause: &Error{Kind: ErrUnknown, Cause: inner}}
	if KindOf(deep) != ErrRateLimit {
		t.Fatalf("deep chain: %v", KindOf(deep))
	}
	// The first known kind in the chain wins.
	known := &Error{Kind: ErrAuth, Cause: inner}
	if KindOf(known) != ErrAuth {
		t.Fatalf("first known kind: %v", KindOf(known))
	}
	// A joined error is a tree, not a chain: the first *Error in branch
	// order is found, as errors.AsType does.
	if KindOf(errors.Join(inner, errors.New("x"))) != ErrRateLimit {
		t.Fatalf("join: %v", KindOf(errors.Join(inner, errors.New("x"))))
	}
	if KindOf(&Error{Kind: ErrUnknown, Cause: &Error{Kind: ErrUnknown}}) != ErrUnknown {
		t.Fatal("unknown chain should stay unknown")
	}
}

func TestRetryWrappedError(t *testing.T) {
	inner := &Error{Kind: ErrRateLimit, RetryAfter: 10 * time.Millisecond}
	outer := &Error{Kind: ErrUnknown, Message: "wrapped", Cause: inner}
	// The default policy retries it.
	s := &script{attempts: [][]step{{fail(outer)}, finishSteps()}}
	if _, err := drain(WithRetry(fast)(s), t.Context(), &Request{}); err != nil || s.calls() != 2 {
		t.Fatalf("calls %d, err %v", s.calls(), err)
	}
	// A hook sees the retryable kind and its RetryAfter.
	s = &script{attempts: [][]step{{fail(outer)}, finishSteps()}}
	var got Retry
	p := fast
	p.OnRetry = func(_ context.Context, r Retry) *Request { got = r; return r.Request }
	if _, err := drain(WithRetry(p)(s), t.Context(), &Request{}); err != nil {
		t.Fatal(err)
	}
	if s.calls() != 2 || !got.Retryable || got.Delay != 10*time.Millisecond {
		t.Fatalf("calls %d, retry %+v", s.calls(), got)
	}
}

// Wrap applies middleware as listed: an idle timer inside the retries, by
// order or by RetryPolicy.IdleTimeout, gives each attempt its own; one
// outside them ends the whole call.
func TestWrapIdleRetryOrder(t *testing.T) {
	idle := IdleTimeout{First: 50 * time.Millisecond, Between: 50 * time.Millisecond}
	both := fast
	both.IdleTimeout = idle
	for _, tc := range []struct {
		name  string
		mw    []Middleware
		calls int
	}{
		{"policy", []Middleware{WithRetry(both)}, 3},
		{"retry first", []Middleware{WithRetry(fast), WithIdleTimeout(idle)}, 3},
		{"idle first", []Middleware{WithIdleTimeout(idle), WithRetry(fast)}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &script{attempts: [][]step{{ev(EventStart), hang}, {ev(EventStart), hang}, finishSteps()}}
				r, err := Generate(t.Context(), Wrap(s, tc.mw...), &Request{})
				if s.calls() != tc.calls {
					t.Errorf("%d calls, want %d", s.calls(), tc.calls)
				}
				if tc.calls == 1 {
					if !errors.Is(err, ErrIdleTimeout) {
						t.Errorf("err %v, want the idle timeout", err)
					}
				} else if err != nil || r.Finish != FinishStop {
					t.Errorf("err %v, finish %v", err, r.Finish)
				}
			})
		})
	}
}

func TestRequestValidate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		req   *Request
		param string
	}{
		{"negative max tokens", &Request{MaxTokens: -1}, "max_tokens"},
		{"output without schema", &Request{Output: &OutputSchema{Name: "x"}}, "output.schema"},
		{"empty stop", &Request{Stop: []string{"ok", ""}}, "stop"},
		{"budget with thinking off", &Request{Reasoning: &ReasoningConfig{Effort: EffortNone, Budget: 1}}, "reasoning"},
	} {
		err := tc.req.Validate()
		e, _ := errors.AsType[*Error](err)
		param := ""
		if e != nil {
			param = e.Param
		}
		if KindOf(err) != ErrInvalidRequest || param != tc.param {
			t.Errorf("%s: err %v, param %q", tc.name, err, param)
		}
	}
	for _, r := range []*Request{
		nil,
		{},
		{Reasoning: &ReasoningConfig{Effort: EffortNone}},
		{Reasoning: &ReasoningConfig{Effort: EffortHigh, Budget: 2048}},
		{Model: "", MaxTokens: 0, Output: &OutputSchema{Schema: jsontext.Value(`{}`)}, Stop: []string{"a"}},
	} {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
}

// TestKindOfHardened: a malformed error chain cannot hang KindOf, and a
// canceled call hidden under an unknown wrapper is still reported as one.
func TestKindOfHardened(t *testing.T) {
	self := &Error{Kind: ErrUnknown}
	self.Cause = self
	if KindOf(self) != ErrUnknown {
		t.Fatal("self-referential error reported a kind")
	}
	a := &Error{Kind: ErrUnknown}
	b := &Error{Kind: ErrUnknown, Cause: a}
	a.Cause = b
	if KindOf(a) != ErrUnknown {
		t.Fatal("cyclic error reported a kind")
	}

	wrapped := &Error{Kind: ErrUnknown, Cause: context.Canceled}
	if KindOf(wrapped) != ErrCanceled {
		t.Fatalf("canceled under an unknown wrapper: %v", KindOf(wrapped))
	}
}

// TestSetOptionDoesNotWriteIntoSharedSlice: two requests sharing one
// Options slice do not see each other's replacements.
func TestSetOptionDoesNotWriteIntoSharedSlice(t *testing.T) {
	first := &optsA{n: 1}
	r1 := &Request{Options: []Option{first}}
	r2 := &Request{Options: r1.Options}
	r1.SetOption(&optsA{n: 2})
	got, _ := OptionFor[*optsA](r2)
	if got != first || got.n != 1 {
		t.Fatalf("shared slice was written: %+v", got)
	}
	if got, _ := OptionFor[*optsA](r1); got.n != 2 {
		t.Fatalf("SetOption did not replace: %+v", got)
	}
}
