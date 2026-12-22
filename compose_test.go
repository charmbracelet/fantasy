package fantasy

import (
	"context"
	"errors"
	"iter"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestRewrite(t *testing.T) {
	s := &script{attempts: [][]step{finishSteps()}}
	key := struct{ k string }{"ctx"}
	m := Rewrite(func(ctx context.Context, r *Request) (*Request, error) {
		if ctx.Value(key) != 1 {
			t.Error("fn did not get the call's context")
		}
		r.MaxTokens++
		r.Messages = append(slices.Clip(r.Messages), User("more"))
		return r, nil
	})(s)
	req := &Request{MaxTokens: 1, Messages: []Message{User("hi")}}
	stream := m.Stream(context.WithValue(t.Context(), key, 1), req)
	for range 2 { // each range of the stream starts from the caller's request
		if _, err := Collect(stream); err != nil {
			t.Fatal(err)
		}
	}
	if req.MaxTokens != 1 || len(req.Messages) != 1 {
		t.Errorf("the caller's request changed: %+v", req)
	}
	for _, r := range s.reqs {
		if r.MaxTokens != 2 || len(r.Messages) != 2 {
			t.Errorf("sent %+v", r)
		}
	}
	if d := Describe(m); d.API != "fake" {
		t.Errorf("Describe through Rewrite: %+v", d)
	}
}

func TestRewriteError(t *testing.T) {
	want := errors.New("no")
	for _, tc := range []struct {
		name string
		err  error
	}{{"error", want}, {"nil request", nil}} {
		s := &script{attempts: [][]step{finishSteps()}}
		m := Rewrite(func(context.Context, *Request) (*Request, error) { return nil, tc.err })(s)
		kinds, err := drain(m, t.Context(), &Request{})
		if err == nil || tc.err != nil && err != tc.err || len(kinds) != 0 || s.calls() != 0 {
			t.Errorf("%s: %v after %v, %d calls", tc.name, err, kinds, s.calls())
		}
	}
}

func TestAt(t *testing.T) {
	s := &script{attempts: [][]step{finishSteps()}}
	data := []byte("big file")
	req := &Request{Model: "caller", Messages: []Message{{Role: RoleUser, Parts: []Part{FilePart("text/plain", data)}}}}
	if _, err := drain(At(s, "bound"), t.Context(), req); err != nil {
		t.Fatal(err)
	}
	got := s.reqs[0]
	if got.Model != "bound" || req.Model != "caller" {
		t.Errorf("sent model %q, caller's is now %q", got.Model, req.Model)
	}
	if &got.Messages[0].Parts[0].File.Data[0] != &data[0] {
		t.Error("At copied the file")
	}
	if Describe(At(s, "bound")).API != "fake" {
		t.Error("At hides the model")
	}
}

func TestFallback(t *testing.T) {
	usage := step{ev: Event{Kind: EventUsage, Usage: &Usage{InputTokens: 7}}}
	overload := &Error{Kind: ErrOverloaded, API: "x", RetryAfter: time.Hour}
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		// a fails after its response opened, b refuses the request, c answers.
		a := &script{attempts: [][]step{{ev(EventStart), usage, fail(overload)}}}
		b := &script{attempts: [][]step{{kindErr(ErrContextOverflow)}}}
		c := &script{attempts: [][]step{finishSteps()}}
		d := &script{attempts: [][]step{finishSteps()}}
		kinds, err := drain(Fallback(nil, At(a, "a"), nil, At(b, "b"), At(c, "c"), d), t.Context(), &Request{Model: "x"})
		want := []EventKind{EventStart, EventPartStart, EventTextDelta, EventPartEnd, EventFinish}
		if err != nil || !slices.Equal(kinds, want) {
			t.Errorf("%v, %v: the failed attempts must be invisible", kinds, err)
		}
		if a.calls() != 1 || b.calls() != 1 || c.calls() != 1 || d.calls() != 0 {
			t.Errorf("calls %d %d %d %d", a.calls(), b.calls(), c.calls(), d.calls())
		}
		if a.reqs[0].Model != "a" || b.reqs[0].Model != "b" || c.reqs[0].Model != "c" {
			t.Error("each model must get its own name")
		}
		if waited := time.Since(began); waited != 0 {
			t.Errorf("waited %v", waited)
		}
	})
}

func TestFallbackErrors(t *testing.T) {
	last := &Error{Kind: ErrAuth, API: "y"}
	ok := func() *script { return &script{attempts: [][]step{finishSteps()}} }

	if _, err := drain(Fallback(&script{attempts: [][]step{{kindErr(ErrOverloaded)}}}, &script{attempts: [][]step{{fail(last)}}}), t.Context(), &Request{}); err != last {
		t.Errorf("all failed: %v, want the last error, bare", err)
	}
	for _, m := range []Model{Fallback(), Fallback(nil, nil)} {
		if _, err := drain(m, t.Context(), &Request{}); KindOf(err) != ErrInvalidRequest {
			t.Errorf("no models: %v", err)
		}
		if d := Describe(m); d != (Description{}) || NewEncodeCache(m) != nil {
			t.Errorf("no models: described as %+v", d)
		}
	}

	// After output the error belongs to the caller.
	next := ok()
	kinds, err := drain(Fallback(&script{attempts: [][]step{{ev(EventStart), ev(EventPartStart), fail(last)}}}, next), t.Context(), &Request{})
	if err != last || next.calls() != 0 || !slices.Equal(kinds, []EventKind{EventStart, EventPartStart}) {
		t.Errorf("after output: %v, %v, %d calls", kinds, err, next.calls())
	}

	// A canceled call must not try the others.
	ctx, cancel := context.WithCancel(t.Context())
	next = ok()
	canceled := ModelFunc(func(ctx context.Context, _ *Request) iter.Seq2[Event, error] {
		return func(yield func(Event, error) bool) {
			cancel()
			yield(Event{}, ctx.Err())
		}
	})
	if _, err := drain(Fallback(canceled, next), ctx, &Request{}); !errors.Is(err, context.Canceled) || next.calls() != 0 {
		t.Errorf("canceled: %v, %d calls", err, next.calls())
	}

	// A caller that stops is not a failure.
	next = ok()
	for range Fallback(ok(), next).Stream(t.Context(), &Request{}) {
		break
	}
	if next.calls() != 0 {
		t.Error("a break moved on to the next model")
	}
}

func TestFallbackDescribesFirst(t *testing.T) {
	s := &script{attempts: [][]step{finishSteps()}}
	if d := Describe(WithRetry(fast)(Fallback(nil, s))); d.API != "fake" {
		t.Errorf("%+v", d)
	}
}

func TestPartCached(t *testing.T) {
	p := TextPart("x")
	if got := p.Cached(); got.Cache == nil || got.Cache.TTL != 0 || got.Text != "x" {
		t.Errorf("%+v", got)
	}
	if got := p.Cached(time.Hour); got.Cache == nil || got.Cache.TTL != time.Hour {
		t.Errorf("%+v", got)
	}
	if p.Cache != nil {
		t.Error("Cached changed its receiver")
	}
}

func TestCacheConversation(t *testing.T) {
	reasoning := Part{Kind: PartReasoning, Reasoning: &Reasoning{Text: "hm"}}
	result := ToolResultPart(ToolResult{CallID: "c"})
	hinted := TextPart("mine").Cached(time.Minute)
	marks := func(parts []Part) (at []int) {
		for i, p := range parts {
			if p.Cache != nil {
				at = append(at, i)
			}
		}
		return at
	}
	for _, tc := range []struct {
		name   string
		system []Part
		msgs   []Message
		sys    []int    // marked system parts
		want   [][2]int // marked {message, part}
	}{
		{"empty", nil, nil, nil, nil},
		{"last of each", []Part{TextPart("a"), TextPart("b")}, []Message{User("1"), Assistant("2"), {Role: RoleUser, Parts: []Part{TextPart("3"), TextPart("4")}}}, []int{1}, [][2]int{{2, 1}}},
		{"empty text", []Part{TextPart("a"), TextPart("")}, []Message{User("1"), User("")}, []int{0}, [][2]int{{0, 0}}},
		{"no parts", nil, []Message{User("1"), {Role: RoleUser}}, nil, [][2]int{{0, 0}}},
		{"reasoning last", nil, []Message{{Role: RoleAssistant, Parts: []Part{TextPart("a"), reasoning}}}, nil, [][2]int{{0, 0}}},
		{"tool result", nil, []Message{User("1"), {Role: RoleTool, Parts: []Part{result, result}}}, nil, [][2]int{{1, 1}}},
		{"nothing to mark", nil, []Message{{Role: RoleAssistant, Parts: []Part{reasoning}}}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &script{attempts: [][]step{finishSteps()}}
			req := &Request{System: tc.system, Messages: tc.msgs}
			before := req.Clone()
			m := CacheConversation(time.Hour)(s)
			if _, err := drain(m, t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(req, before) {
				t.Error("the caller's request changed")
			}
			got := s.reqs[0]
			var at [][2]int
			for i, msg := range got.Messages {
				for _, j := range marks(msg.Parts) {
					at = append(at, [2]int{i, j})
					if msg.Parts[j].Cache.TTL != time.Hour {
						t.Errorf("ttl %v", msg.Parts[j].Cache.TTL)
					}
				}
			}
			if !slices.Equal(marks(got.System), tc.sys) || !slices.Equal(at, tc.want) {
				t.Errorf("marked system %v, messages %v", marks(got.System), at)
			}
			if Describe(m).API != "fake" {
				t.Error("the middleware hides the model")
			}
		})
	}

	s := &script{attempts: [][]step{finishSteps()}}
	if _, err := drain(CacheConversation(time.Hour)(s), t.Context(), &Request{Messages: []Message{{Role: RoleUser, Parts: []Part{hinted}}}}); err != nil {
		t.Fatal(err)
	}
	if got := s.reqs[0].Messages[0].Parts[0].Cache.TTL; got != time.Minute {
		t.Errorf("a hint the caller set became %v", got)
	}

	// An earlier hint keeps its TTL beside the longer one added here, which
	// is the mix the CacheConversation doc warns about.
	s = &script{attempts: [][]step{finishSteps()}}
	if _, err := drain(CacheConversation(time.Hour)(s), t.Context(), &Request{System: []Part{hinted}, Messages: []Message{User("hi")}}); err != nil {
		t.Fatal(err)
	}
	if sys, last := s.reqs[0].System[0].Cache.TTL, s.reqs[0].Messages[0].Parts[0].Cache.TTL; sys != time.Minute || last != time.Hour {
		t.Errorf("ttls %v and %v", sys, last)
	}
}

// A stream that ends with nothing to show, and neither an error nor a
// finish, is a failed call.
func TestEmptyStreamFails(t *testing.T) {
	usage := step{ev: Event{Kind: EventUsage, Usage: &Usage{InputTokens: 7}}}
	for name, steps := range map[string][]step{
		"nothing":         {},
		"keepalive":       {ev(EventKeepalive)},
		"start and usage": {ev(EventStart), usage},
	} {
		t.Run(name, func(t *testing.T) {
			empty := &script{attempts: [][]step{steps}}
			next := &script{attempts: [][]step{finishSteps()}}
			kinds, err := drain(Fallback(empty, next), t.Context(), &Request{})
			kinds = slices.DeleteFunc(kinds, func(k EventKind) bool { return k == EventKeepalive })
			want := []EventKind{EventStart, EventPartStart, EventTextDelta, EventPartEnd, EventFinish}
			if err != nil || !slices.Equal(kinds, want) || empty.calls() != 1 || next.calls() != 1 {
				t.Errorf("Fallback: %v, %v, calls %d and %d", kinds, err, empty.calls(), next.calls())
			}

			_, err = Generate(t.Context(), Fallback(empty), &Request{})
			if !errors.Is(err, ErrNoFinish) || KindOf(err) != ErrTransient {
				t.Errorf("alone: %v", err)
			}
			if e, ok := errors.AsType[*Error](err); !ok || e.API != "fake" {
				t.Errorf("alone: %+v", e)
			}

			retried := &script{attempts: [][]step{steps, finishSteps()}}
			if _, err := Generate(t.Context(), WithRetry(fast)(retried), &Request{}); err != nil || retried.calls() != 2 {
				t.Errorf("WithRetry: %v, %d calls", err, retried.calls())
			}
		})
	}
}

func TestComposeNil(t *testing.T) {
	keep := func(_ context.Context, r *Request) (*Request, error) { return r, nil }
	if m := Rewrite(keep)(nil); m != nil {
		t.Errorf("Rewrite of nil: %#v", m)
	}
	if m := At(nil, "x"); m != nil {
		t.Errorf("At of nil: %#v", m)
	}
	s := &script{attempts: [][]step{finishSteps()}}
	if _, err := drain(Fallback(At(nil, "x"), s), t.Context(), &Request{Model: "m"}); err != nil || s.calls() != 1 || s.reqs[0].Model != "m" {
		t.Errorf("Fallback past a nil model: %v, %d calls", err, s.calls())
	}

	s = &script{attempts: [][]step{finishSteps()}}
	called := false
	rewrite := Rewrite(func(_ context.Context, r *Request) (*Request, error) { called = true; return r, nil })(s)
	for _, m := range []Model{rewrite, At(s, "x")} {
		kinds, err := drain(m, t.Context(), nil)
		if KindOf(err) != ErrInvalidRequest || len(kinds) != 0 {
			t.Errorf("nil request: %v after %v", err, kinds)
		}
	}
	if called || s.calls() != 0 {
		t.Errorf("a nil request reached fn (%v) or the model (%d calls)", called, s.calls())
	}
}
