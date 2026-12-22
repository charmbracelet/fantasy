package fantasy

import (
	"context"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// codecs are the two JSON packages persisted fantasy values must survive.
var codecs = []struct {
	name      string
	marshal   func(any) ([]byte, error)
	unmarshal func([]byte, any) error
}{
	{"v2", func(v any) ([]byte, error) { return json.Marshal(v) }, func(b []byte, v any) error { return json.Unmarshal(b, v) }},
	{"v1", jsonv1.Marshal, jsonv1.Unmarshal},
}

func TestCacheHintJSON(t *testing.T) {
	hour := &CacheHint{TTL: time.Hour}
	msg := Message{Role: RoleUser, Parts: []Part{{Kind: PartText, Text: "x", Cache: hour}, {Kind: PartText, Text: "y", Cache: &CacheHint{}}}}
	spec := ToolSpec{Name: "t", Schema: jsontext.Value(`{"type":"object"}`), Cache: &CacheHint{TTL: 5 * time.Minute}}
	for _, c := range codecs {
		t.Run(c.name, func(t *testing.T) {
			b, err := c.marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), `"cache":{"ttl":"1h0m0s"}`) || !strings.Contains(string(b), `"cache":{}`) {
				t.Errorf("message JSON %s", b)
			}
			var m Message
			if err := c.unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(m, msg) {
				t.Errorf("message round trip: %+v", m)
			}

			b, err = c.marshal(msg.Parts[0])
			if err != nil {
				t.Fatal(err)
			}
			var p Part
			if err := c.unmarshal(b, &p); err != nil || !reflect.DeepEqual(p, msg.Parts[0]) {
				t.Errorf("part round trip %s: %+v %v", b, p, err)
			}

			b, err = c.marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), `"cache":{"ttl":"5m0s"}`) {
				t.Errorf("tool spec JSON %s", b)
			}
			var s ToolSpec
			if err := c.unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
			// v1 compacts raw values the same way, so the specs match.
			if !reflect.DeepEqual(s, spec) {
				t.Errorf("tool spec round trip: %+v", s)
			}
		})
	}
}

func TestCacheHintDecode(t *testing.T) {
	for in, want := range map[string]time.Duration{
		`{}`:                            0,
		`{"ttl":null}`:                  0,
		`{"ttl":"90s","other":[1,2]}`:   90 * time.Second,
		`{"x":{"ttl":"1s"},"ttl":"2h"}`: 2 * time.Hour,
		`{"ttl":3600000000000}`:         time.Hour, // what encoding/json wrote for a Duration
	} {
		for _, c := range codecs {
			var h CacheHint
			if err := c.unmarshal([]byte(in), &h); err != nil || h.TTL != want {
				t.Errorf("%s %s: %v %v, want %v", c.name, in, h.TTL, err, want)
			}
		}
	}
	for _, in := range []string{`{"ttl":"soon"}`, `{"ttl":true}`, `[]`, `"1h"`} {
		for _, c := range codecs {
			var h CacheHint
			if err := c.unmarshal([]byte(in), &h); err == nil {
				t.Errorf("%s %s: no error", c.name, in)
			}
		}
	}
}

func TestEnumJSON(t *testing.T) {
	type rec struct {
		Role   Role         `json:"role"`
		Kind   PartKind     `json:"kind"`
		Finish FinishReason `json:"finish"`
	}
	for _, c := range codecs {
		var r rec
		if err := c.unmarshal([]byte(`{"role":"system","kind":"citation","finish":"pause_turn"}`), &r); err != nil {
			t.Fatalf("%s: unknown names must decode: %v", c.name, err)
		}
		if r != (rec{Finish: FinishUnknown}) {
			t.Errorf("%s: unknown names decoded to %+v, want zero and FinishUnknown", c.name, r)
		}
		b, err := c.marshal(rec{})
		if err != nil || string(b) != `{"role":"","kind":"","finish":""}` {
			t.Errorf("%s: zero values marshal to %s %v", c.name, b, err)
		}
		if err := c.unmarshal(b, &r); err != nil || r != (rec{}) {
			t.Errorf("%s: zero values round trip to %+v %v", c.name, r, err)
		}
		for _, bad := range []rec{{Role: 9}, {Kind: PartProvider + 1}, {Finish: FinishContentFilter + 1}} {
			if b, err := c.marshal(bad); err == nil {
				t.Errorf("%s: %+v marshaled to %s", c.name, bad, b)
			}
		}
	}
	b, err := json.Marshal(rec{RoleTool, PartToolResult, FinishToolCalls})
	if err != nil || string(b) != `{"role":"tool","kind":"tool_result","finish":"tool_calls"}` {
		t.Errorf("named values: %s %v", b, err)
	}
}

func TestErrorKindIs(t *testing.T) {
	err := fmt.Errorf("step: %w", &Error{Kind: ErrRateLimit, API: "x"})
	if !errors.Is(err, ErrRateLimit) || errors.Is(err, ErrQuota) {
		t.Error("errors.Is does not match the kind")
	}
	var e error = ErrOverloaded
	if e.Error() != "overloaded" {
		t.Errorf("ErrorKind.Error() = %q", e.Error())
	}
	// A kind found deeper in the chain matches too.
	inner := &Error{Kind: ErrCanceled, Cause: &Error{Kind: ErrTransient}}
	if !errors.Is(inner, ErrTransient) || !errors.Is(inner, ErrCanceled) {
		t.Error("chain")
	}
	if errors.Is(context.Canceled, ErrCanceled) || KindOf(context.Canceled) != ErrCanceled {
		t.Error("bare context errors: KindOf maps them, errors.Is does not")
	}
}

func TestRequestClone(t *testing.T) {
	temp := 0.5
	r := &Request{
		Model:       "m",
		System:      []Part{TextPart("s")},
		Messages:    []Message{User("a")},
		Tools:       []ToolSpec{{Name: "t"}},
		Stop:        []string{"x"},
		Temperature: &temp,
		Reasoning:   &ReasoningConfig{Effort: EffortHigh},
		Header:      http.Header{"X-A": {"1"}},
		Extra:       map[string]jsontext.Value{"k": jsontext.Value("1")},
	}
	c := r.Clone()
	if !reflect.DeepEqual(c, r) {
		t.Fatalf("clone differs: %+v", c)
	}
	c.System[0] = TextPart("changed")
	c.Messages[0] = User("changed")
	c.Messages = append(c.Messages, User("more"))
	c.Tools[0].Name = "changed"
	c.Stop[0] = "changed"
	*c.Temperature = 1
	c.Reasoning.Effort = EffortLow
	c.Header.Set("X-A", "2")
	c.Extra["k"] = jsontext.Value("2")
	if r.System[0].Text != "s" || r.Messages[0].Text() != "a" || len(r.Messages) != 1 || r.Tools[0].Name != "t" || r.Stop[0] != "x" ||
		*r.Temperature != 0.5 || r.Reasoning.Effort != EffortHigh || r.Header.Get("X-A") != "1" || string(r.Extra["k"]) != "1" {
		t.Errorf("editing the clone changed the original: %+v", r)
	}
	if (*Request)(nil).Clone() != nil {
		t.Error("nil clone")
	}
}

func TestUsageHelpers(t *testing.T) {
	if !(Usage{}).IsZero() || (Usage{CostUSD: 0.1}).IsZero() {
		t.Error("IsZero")
	}
	u := Usage{InputTokens: 100, CacheReadTokens: 60, CacheWriteTokens: 10}
	if u.FreshInputTokens() != 30 {
		t.Errorf("fresh %d", u.FreshInputTokens())
	}
	if (Usage{InputTokens: 5, CacheReadTokens: 9}).FreshInputTokens() != 0 {
		t.Error("fresh went negative")
	}
}

func TestAccumulatorRestart(t *testing.T) {
	hello := TextPart("hello")
	call := ToolCallPart(ToolCall{ID: "c", Name: "t", Input: jsontext.Value(`{}`)})
	var a Accumulator
	for _, ev := range []Event{
		{Kind: EventStart, Info: &ResponseInfo{ID: "r1"}},
		{Kind: EventUsage, Usage: &Usage{InputTokens: 10}},
		{Kind: EventPartStart, Index: 0, Part: &Part{Kind: PartToolCall}},
		{Kind: EventPartEnd, Index: 0, Part: &call},
		{Kind: EventKeepalive},
	} {
		a.Add(ev)
	}
	first := a.Response()
	for _, ev := range []Event{
		{Kind: EventStart, Info: &ResponseInfo{ID: "r2"}},
		{Kind: EventPartStart, Index: 0, Part: &Part{Kind: PartText}},
		{Kind: EventKeepalive},
		{Kind: EventPartEnd, Index: 0, Part: &hello},
		{Kind: EventUsage, Usage: &Usage{OutputTokens: 2}},
		{Kind: EventFinish, Finish: FinishStop, Info: &ResponseInfo{FinishRaw: "end_turn"}},
	} {
		a.Add(ev)
	}
	r := a.Response()
	if r.Info.ID != "r2" || r.Info.FinishRaw != "end_turn" || len(r.Message.Parts) != 1 || r.Text() != "hello" || r.Usage != (Usage{OutputTokens: 2}) || !a.Finished() {
		t.Errorf("after restart %+v", r)
	}
	if len(first.Message.Parts) != 1 || first.Message.Parts[0].Kind != PartToolCall {
		t.Errorf("restart rewrote an earlier Response: %+v", first.Message.Parts)
	}
}

// TestAccumulatorFinishMessage: the finish event's explanation reaches the
// Response next to FinishRaw.
func TestAccumulatorFinishMessage(t *testing.T) {
	var a Accumulator
	a.Add(Event{Kind: EventStart, Info: &ResponseInfo{ID: "r"}})
	a.Add(Event{Kind: EventFinish, Finish: FinishUnknown, Info: &ResponseInfo{FinishRaw: "MALFORMED_FUNCTION_CALL", FinishMessage: "bad call"}})
	if r := a.Response(); r.Info.FinishRaw != "MALFORMED_FUNCTION_CALL" || r.Info.FinishMessage != "bad call" || r.Finish != FinishUnknown {
		t.Errorf("%+v", r.Info)
	}
}

func TestKeepaliveIgnoredByCollect(t *testing.T) {
	text := TextPart("hi")
	r, err := Collect(stream(
		Event{Kind: EventKeepalive},
		Event{Kind: EventStart, Info: &ResponseInfo{ID: "r"}},
		Event{Kind: EventKeepalive},
		Event{Kind: EventPartStart, Part: &Part{Kind: PartText}},
		Event{Kind: EventPartEnd, Part: &text},
		Event{Kind: EventKeepalive},
		Event{Kind: EventFinish, Finish: FinishStop},
	).Stream(t.Context(), nil))
	if err != nil || r.Text() != "hi" || r.Info.ID != "r" {
		t.Fatalf("%+v %v", r, err)
	}
}

// Keepalives keep an idle timer alive: each gap here is shorter than the
// budget, but the gap between real events is longer. The virtual clock
// makes the arithmetic exact: events at 30, 60, 90, 120 and 150ms against
// a 60ms budget, and 150ms in all.
func TestIdleTimeoutKeepalive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const d = 60 * time.Millisecond
		ka := step{ev: Event{Kind: EventKeepalive}, wait: d / 2}
		steps := []step{ev(EventStart), ka, ka, ka, ka, {ev: Event{Kind: EventFinish}, wait: d / 2}}
		start := time.Now()
		kinds, err := drain(WithIdleTimeout(IdleTimeout{First: d, Between: d})(&script{attempts: [][]step{steps}}), t.Context(), &Request{})
		if err != nil {
			t.Fatal(err)
		}
		want := []EventKind{EventStart, EventKeepalive, EventKeepalive, EventKeepalive, EventKeepalive, EventFinish}
		if !slices.Equal(kinds, want) {
			t.Errorf("kinds %v", kinds)
		}
		if got := time.Since(start); got != 5*d/2 {
			t.Errorf("stream took %v of virtual time, want %v: a keepalive did not pass at its time", got, 5*d/2)
		}
	})
}

// A keepalive before output is passed on and does not count as output:
// the attempt can still be retried.
func TestRetryKeepalive(t *testing.T) {
	s := &script{attempts: [][]step{
		{ev(EventKeepalive), ev(EventStart), ev(EventKeepalive), kindErr(ErrOverloaded)},
		finishSteps(),
	}}
	kinds, err := drain(WithRetry(fast)(s), t.Context(), &Request{})
	if err != nil || s.calls() != 2 {
		t.Fatalf("calls %d err %v", s.calls(), err)
	}
	want := []EventKind{EventKeepalive, EventKeepalive, EventStart, EventPartStart, EventTextDelta, EventPartEnd, EventFinish}
	if !slices.Equal(kinds, want) {
		t.Errorf("kinds %v, want %v", kinds, want)
	}
}

// An EventKeepalive costs nothing when nobody looks at it.
func TestKeepaliveAllocs(t *testing.T) {
	var a Accumulator
	a.Add(Event{Kind: EventStart})
	if n := testing.AllocsPerRun(100, func() { a.Add(Event{Kind: EventKeepalive}) }); n != 0 {
		t.Errorf("%v allocs per keepalive", n)
	}
}

// FuzzCacheHint holds the two JSON paths to each other: whatever v2
// accepts v1 accepts with the same TTL (v1 is laxer: duplicate names,
// invalid UTF-8), and what v2 accepts round-trips.
func FuzzCacheHint(f *testing.F) {
	for _, s := range []string{`{}`, `{"ttl":"1h"}`, `{"ttl":5}`, `{"ttl":null,"a":[{}]}`, `{"ttl":"1h","ttl":"2h"}`, `null`, `{"ttl":"-1.5µs"}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		var h1, h2 CacheHint
		err1 := jsonv1.Unmarshal(b, &h1)
		err2 := json.Unmarshal(b, &h2)
		if err2 != nil {
			return
		}
		if err1 != nil {
			t.Fatalf("v2 accepts, v1 err %v", err1)
		}
		if h1 != h2 {
			t.Fatalf("v1 %v, v2 %v", h1.TTL, h2.TTL)
		}
		out, err := json.Marshal(h2)
		if err != nil {
			t.Fatal(err)
		}
		var back CacheHint
		if err := json.Unmarshal(out, &back); err != nil || back != h2 {
			t.Fatalf("round trip %s: %v %v", out, back.TTL, err)
		}
	})
}

// Model is frozen: a method added to it breaks every middleware and
// ModelFunc, so new capabilities go in optional interfaces found through
// Unwrap (see its doc, and TestDescribe for the walk).
func TestModelFrozen(t *testing.T) {
	var got []string
	for m := range reflect.TypeFor[Model]().Methods() {
		got = append(got, m.Name)
	}
	if !slices.Equal(got, []string{"Stream"}) {
		t.Errorf("Model methods %v: add an optional interface instead", got)
	}
}

// TestKindOfBareKind: a returned ErrorKind classifies as itself.
func TestKindOfBareKind(t *testing.T) {
	if k := KindOf(fmt.Errorf("wrap: %w", ErrRateLimit)); k != ErrRateLimit {
		t.Fatalf("KindOf = %v", k)
	}
}
