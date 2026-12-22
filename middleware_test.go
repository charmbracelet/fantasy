package fantasy

import (
	"context"
	"errors"
	"iter"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// step is one item a scripted attempt yields; hang blocks until ctx ends
// and then fails the way the api clients do.
type step struct {
	ev   Event
	err  error
	hang bool
	wait time.Duration
}

func ev(k EventKind) step      { return step{ev: Event{Kind: k}} }
func fail(err error) step      { return step{err: err} }
func kindErr(k ErrorKind) step { return fail(&Error{Kind: k, API: "x"}) }

var hang = step{hang: true}

func finishSteps() []step {
	return []step{ev(EventStart), ev(EventPartStart), ev(EventTextDelta), ev(EventPartEnd), {ev: Event{Kind: EventFinish, Finish: FinishStop}}}
}

// script is a Model that plays one attempt per call, repeating the last.
type script struct {
	mu       sync.Mutex
	attempts [][]step
	reqs     []*Request
}

func (s *script) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

func (s *script) Describe() Description { return Description{API: "fake", BaseURL: "http://fake"} }

func (s *script) Stream(ctx context.Context, req *Request) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		s.mu.Lock()
		n := len(s.reqs)
		s.reqs = append(s.reqs, req)
		steps := s.attempts[min(n, len(s.attempts)-1)]
		s.mu.Unlock()
		for _, st := range steps {
			if st.wait > 0 {
				select {
				case <-time.After(st.wait):
				case <-ctx.Done():
				}
			}
			switch {
			case st.hang:
				<-ctx.Done()
				yield(Event{}, &Error{Kind: ErrCanceled, API: "fake", Cause: ctx.Err()})
				return
			case st.err != nil:
				yield(Event{}, st.err)
				return
			case ctx.Err() != nil:
				yield(Event{}, &Error{Kind: ErrCanceled, API: "fake", Cause: ctx.Err()})
				return
			}
			if !yield(st.ev, nil) {
				return
			}
		}
	}
}

// drain collects the kinds seen and the final error.
func drain(m Model, ctx context.Context, req *Request) ([]EventKind, error) {
	var kinds []EventKind
	for e, err := range m.Stream(ctx, req) {
		if err != nil {
			return kinds, err
		}
		kinds = append(kinds, e.Kind)
	}
	return kinds, nil
}

var fast = RetryPolicy{Delay: time.Millisecond, MaxDelay: 50 * time.Millisecond}

func TestRetryKinds(t *testing.T) {
	for _, tc := range []struct {
		first step
		calls int
	}{
		{kindErr(ErrRateLimit), 2},
		{kindErr(ErrOverloaded), 2},
		{kindErr(ErrTransient), 2},
		{kindErr(ErrAuth), 1},
		{kindErr(ErrInvalidRequest), 1},
		{kindErr(ErrQuota), 1},
		{kindErr(ErrContentFilter), 1},
		{kindErr(ErrContextOverflow), 1},
		{kindErr(ErrReasoningRejected), 1},
		{kindErr(ErrNotFound), 1},
		{kindErr(ErrCanceled), 1},
		{fail(errors.New("plain")), 1},
		{fail(context.Canceled), 1},
	} {
		s := &script{attempts: [][]step{{tc.first}, finishSteps()}}
		_, err := drain(WithRetry(fast)(s), t.Context(), &Request{})
		if s.calls() != tc.calls {
			t.Errorf("%v: %d calls, want %d", tc.first.err, s.calls(), tc.calls)
		}
		if (tc.calls == 2) != (err == nil) {
			t.Errorf("%v: err %v", tc.first.err, err)
		}
	}
}

func TestRetryAttemptsCap(t *testing.T) {
	last := &Error{Kind: ErrOverloaded, API: "x", Message: "last"}
	s := &script{attempts: [][]step{{kindErr(ErrOverloaded)}, {kindErr(ErrOverloaded)}, {fail(last)}}}
	p := fast
	p.Attempts = 3
	_, err := drain(WithRetry(p)(s), t.Context(), &Request{})
	var re *RetryError
	if s.calls() != 3 || !errors.As(err, &re) || re.Attempts != 3 || re.Err != last {
		t.Fatalf("%d calls, err %v; want 3 calls and RetryError{3, last}", s.calls(), err)
	}
	if !errors.Is(err, last) || errors.Is(err, ErrRateLimit) || KindOf(err) != ErrOverloaded {
		t.Fatalf("RetryError hides the last error: %v", err)
	}
}

func TestRetryNeverAfterOutput(t *testing.T) {
	s := &script{attempts: [][]step{{ev(EventStart), ev(EventPartStart), kindErr(ErrOverloaded)}, finishSteps()}}
	kinds, err := drain(WithRetry(fast)(s), t.Context(), &Request{})
	if s.calls() != 1 || KindOf(err) != ErrOverloaded {
		t.Fatalf("%d calls, err %v", s.calls(), err)
	}
	if !slices.Equal(kinds, []EventKind{EventStart, EventPartStart}) {
		t.Fatalf("kinds %v", kinds)
	}
}

func TestRetryHoldsStart(t *testing.T) {
	a := step{ev: Event{Kind: EventStart, Info: &ResponseInfo{ID: "a"}}}
	b := step{ev: Event{Kind: EventStart, Info: &ResponseInfo{ID: "b"}}}
	usage := func(u Usage) step { return step{ev: Event{Kind: EventUsage, Usage: &u}} }
	// Anthropic opens with message_start, which is Start plus input usage,
	// and can still fail with overloaded_error before any block.
	s := &script{attempts: [][]step{
		{a, usage(Usage{InputTokens: 9}), kindErr(ErrOverloaded)},
		append([]step{b, usage(Usage{InputTokens: 10}), usage(Usage{CacheReadTokens: 4})}, finishSteps()[1:]...),
	}}
	var kinds []EventKind
	var acc Accumulator
	var failed Usage
	p := fast
	p.OnRetry = func(_ context.Context, r Retry) *Request { failed = r.Usage; return r.Request }
	for e, err := range WithRetry(p)(s).Stream(t.Context(), &Request{}) {
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, e.Kind)
		acc.Add(e)
	}
	r := acc.Response()
	if failed != (Usage{InputTokens: 9}) {
		t.Fatalf("failed attempt's usage %+v", failed)
	}
	if s.calls() != 2 || r.Info.ID != "b" || r.Usage != (Usage{InputTokens: 10, CacheReadTokens: 4}) {
		t.Fatalf("calls %d, info %+v, usage %+v", s.calls(), r.Info, r.Usage)
	}
	if want := []EventKind{EventStart, EventUsage, EventPartStart, EventTextDelta, EventPartEnd, EventFinish}; !slices.Equal(kinds, want) {
		t.Fatalf("kinds %v, want %v", kinds, want)
	}
	// Held events are delivered ahead of a finish without output.
	s = &script{attempts: [][]step{{a, {ev: Event{Kind: EventFinish}}}}}
	if kinds, err := drain(WithRetry(fast)(s), t.Context(), &Request{}); err != nil || !slices.Equal(kinds, []EventKind{EventStart, EventFinish}) {
		t.Fatalf("kinds %v, err %v", kinds, err)
	}
	// Without a finish the attempt failed, and they are discarded with it.
	for _, steps := range [][]step{{a}, {a, usage(Usage{InputTokens: 1})}} {
		s = &script{attempts: [][]step{steps}}
		kinds, err := drain(WithRetry(fast)(s), t.Context(), &Request{})
		if !errors.Is(err, ErrNoFinish) || len(kinds) != 0 || s.calls() != 4 {
			t.Fatalf("kinds %v, err %v, %d calls", kinds, err, s.calls())
		}
	}
}

// A model whose Usage pointer is reused, as a third-party model might:
// held usage must not alias it.
func TestRetryHeldUsageNotAliased(t *testing.T) {
	m := ModelFunc(func(context.Context, *Request) iter.Seq2[Event, error] {
		return func(yield func(Event, error) bool) {
			var u Usage
			u.InputTokens = 5
			_ = yield(Event{Kind: EventStart}, nil) && yield(Event{Kind: EventUsage, Usage: &u}, nil)
			u = Usage{OutputTokens: 7}
			_ = yield(Event{Kind: EventPartStart, Part: &Part{Kind: PartText}}, nil) &&
				yield(Event{Kind: EventUsage, Usage: &u}, nil) &&
				yield(Event{Kind: EventFinish}, nil)
		}
	})
	r, err := Generate(t.Context(), WithRetry(fast)(m), &Request{})
	if err != nil || r.Usage != (Usage{InputTokens: 5, OutputTokens: 7}) {
		t.Fatalf("usage %+v, err %v", r.Usage, err)
	}
}

func TestRetryAfter(t *testing.T) {
	const after = 40 * time.Millisecond
	s := &script{attempts: [][]step{{fail(&Error{Kind: ErrRateLimit, RetryAfter: after})}, finishSteps()}}
	var got Retry
	p := fast
	p.OnRetry = func(_ context.Context, r Retry) *Request { got = r; return r.Request }
	start := time.Now()
	if _, err := drain(WithRetry(p)(s), t.Context(), &Request{}); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < after {
		t.Fatalf("retried after %v, want >= %v", el, after)
	}
	if got.Delay != after || !got.Retryable || got.Attempt != 1 {
		t.Fatalf("retry %+v", got)
	}

	// Longer than MaxDelay: a hook that insists still waits what the
	// server asked, and is told so.
	s = &script{attempts: [][]step{{fail(&Error{Kind: ErrRateLimit, RetryAfter: after})}, finishSteps()}}
	p = RetryPolicy{Delay: time.Millisecond, MaxDelay: time.Millisecond}
	p.OnRetry = func(_ context.Context, r Retry) *Request { got = r; return r.Request }
	start = time.Now()
	if _, err := drain(WithRetry(p)(s), t.Context(), &Request{}); err != nil || s.calls() != 2 {
		t.Fatal(err, s.calls())
	}
	if el := time.Since(start); el < after || got.Delay != after || got.Retryable {
		t.Fatalf("waited %v, retry %+v", el, got)
	}

	// A kind that is not retryable still reports the server's wait.
	s = &script{attempts: [][]step{{fail(&Error{Kind: ErrQuota, RetryAfter: time.Hour})}}}
	p.OnRetry = func(_ context.Context, r Retry) *Request { got = r; return nil }
	drain(WithRetry(p)(s), t.Context(), &Request{})
	if got.Delay != time.Hour || got.Retryable {
		t.Fatalf("quota retry %+v", got)
	}

	// Longer than MaxDelay: give the error back instead of waiting.
	s = &script{attempts: [][]step{{fail(&Error{Kind: ErrRateLimit, RetryAfter: time.Hour})}, finishSteps()}}
	_, err := drain(WithRetry(fast)(s), t.Context(), &Request{})
	if s.calls() != 1 || KindOf(err) != ErrRateLimit {
		t.Fatalf("%d calls, err %v", s.calls(), err)
	}
}

func TestRetryRewrite(t *testing.T) {
	orig := &Request{Messages: []Message{{Role: RoleAssistant, Parts: []Part{
		{Kind: PartReasoning, Reasoning: &Reasoning{Text: "t", Signature: []byte("sig"), Producer: "messages:old"}},
		TextPart("hi"),
	}}}}
	s := &script{attempts: [][]step{{kindErr(ErrReasoningRejected)}, finishSteps()}}
	var delay time.Duration = -1
	p := fast
	p.OnRetry = func(_ context.Context, r Retry) *Request {
		if KindOf(r.Err) != ErrReasoningRejected {
			return nil
		}
		delay = r.Delay
		next := *r.Request
		next.Messages = Sanitize(next.Messages, "messages", "new")
		return &next
	}
	if _, err := drain(WithRetry(p)(s), t.Context(), orig); err != nil {
		t.Fatal(err)
	}
	if s.calls() != 2 || s.reqs[0] != orig || s.reqs[1] == orig {
		t.Fatalf("requests %v", s.reqs)
	}
	if r := s.reqs[1].Messages[0].Parts[0].Reasoning; r.Signature != nil {
		t.Fatal("rewrite not sent")
	}
	if orig.Messages[0].Parts[0].Reasoning.Signature == nil {
		t.Fatal("caller's request mutated")
	}
	if delay != 0 {
		t.Fatalf("non-retryable kind waited %v", delay)
	}
}

func TestRetryVeto(t *testing.T) {
	s := &script{attempts: [][]step{{kindErr(ErrOverloaded)}, finishSteps()}}
	p := fast
	p.OnRetry = func(context.Context, Retry) *Request { return nil }
	_, err := drain(WithRetry(p)(s), t.Context(), &Request{})
	if s.calls() != 1 || KindOf(err) != ErrOverloaded {
		t.Fatalf("%d calls, err %v", s.calls(), err)
	}
}

func TestRetryCancelDuringWait(t *testing.T) {
	boom := errors.New("boom")
	s := &script{attempts: [][]step{{fail(&Error{Kind: ErrRateLimit, RetryAfter: 30 * time.Second})}}}
	ctx, cancel := context.WithCancelCause(t.Context())
	time.AfterFunc(20*time.Millisecond, func() { cancel(boom) })
	start := time.Now()
	_, err := drain(WithRetry(RetryPolicy{})(s), ctx, &Request{})
	e, _ := errors.AsType[*Error](err)
	if KindOf(err) != ErrCanceled || !errors.Is(err, boom) || e.API != "fake" || s.calls() != 1 || time.Since(start) > 5*time.Second {
		t.Fatalf("err %v (%+v), %d calls, after %v", err, e, s.calls(), time.Since(start))
	}
}

func TestRetryConsumerBreak(t *testing.T) {
	s := &script{attempts: [][]step{finishSteps()}}
	for range WithRetry(fast)(s).Stream(t.Context(), &Request{}) {
		break
	}
	if s.calls() != 1 {
		t.Fatalf("%d calls", s.calls())
	}
}

func TestBackoff(t *testing.T) {
	for _, tc := range []struct {
		retry  int
		lo, hi time.Duration
	}{
		{1, 50 * time.Millisecond, 100 * time.Millisecond},
		{2, 100 * time.Millisecond, 200 * time.Millisecond},
		{3, 200 * time.Millisecond, 400 * time.Millisecond},
		{10, 500 * time.Millisecond, time.Second}, // capped
		{100, 500 * time.Millisecond, time.Second},
	} {
		for range 100 {
			if d := backoff(100*time.Millisecond, time.Second, tc.retry); d < tc.lo || d > tc.hi {
				t.Fatalf("retry %d: %v not in [%v, %v]", tc.retry, d, tc.lo, tc.hi)
			}
		}
	}
}

func TestIdleTimeout(t *testing.T) {
	const d = 100 * time.Millisecond
	const short = d / 5
	late := func(k EventKind) step { return step{ev: Event{Kind: k}, wait: 3 * short} }
	for _, tc := range []struct {
		name           string
		first, between time.Duration
		steps          []step
		want           []EventKind
		msg            string // the idle error's message, "" for none
	}{
		{"before first event", d, d, []step{hang}, nil, "no first event within 100ms"},
		{"between events", d, d, []step{ev(EventStart), ev(EventPartStart), hang}, []EventKind{EventStart, EventPartStart}, "no event for 100ms"},
		{"slow but alive", d, d, []step{ev(EventStart), {ev: Event{Kind: EventPartStart}, wait: d / 10}, {ev: Event{Kind: EventFinish}, wait: d / 10}}, []EventKind{EventStart, EventPartStart, EventFinish}, ""},
		{"model error passes", d, d, []step{ev(EventStart), kindErr(ErrOverloaded)}, []EventKind{EventStart}, ""},
		{"long first, short between", d, short, []step{late(EventStart), hang}, []EventKind{EventStart}, "no event for 20ms"},
		{"no first limit", 0, short, []step{late(EventStart), ev(EventFinish)}, []EventKind{EventStart, EventFinish}, ""},
		{"no first limit, between fires", 0, short, []step{late(EventStart), hang}, []EventKind{EventStart}, "no event for 20ms"},
		{"no between limit", short, 0, []step{ev(EventStart), late(EventPartStart), ev(EventFinish)}, []EventKind{EventStart, EventPartStart, EventFinish}, ""},
		{"no between limit, first fires", short, 0, []step{late(EventStart)}, nil, "no first event within 20ms"},
	} {
		// A bubble's clock only moves when every goroutine is blocked, so
		// each wait below is exact and no scheduler delay can fire a timer.
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				kinds, err := drain(WithIdleTimeout(IdleTimeout{First: tc.first, Between: tc.between})(&script{attempts: [][]step{tc.steps}}), t.Context(), &Request{})
				if !slices.Equal(kinds, tc.want) {
					t.Errorf("kinds %v, want %v", kinds, tc.want)
				}
				if errors.Is(err, ErrIdleTimeout) != (tc.msg != "") {
					t.Fatalf("err %v", err)
				}
				if tc.msg != "" {
					if e, _ := errors.AsType[*Error](err); e.Kind != ErrTransient || e.API != "fake" || e.Message != tc.msg {
						t.Fatalf("idle error %+v", e)
					}
				}
			})
		})
	}
	s := &script{attempts: [][]step{finishSteps()}}
	if WithIdleTimeout(IdleTimeout{})(s) != Model(s) {
		t.Fatal("no limits should leave the model unwrapped")
	}
}

// The caller's time with an event is not the model's silence. On the
// virtual clock the consumer sleeps three budgets with each event in hand;
// a timer left running while it did would have fired by the next event.
func TestIdleTimeoutSlowConsumer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const d = 10 * time.Millisecond
		m := WithIdleTimeout(IdleTimeout{First: d, Between: d})(&script{attempts: [][]step{finishSteps()}})
		n := 0
		for _, err := range m.Stream(t.Context(), &Request{}) {
			if err != nil {
				t.Fatal(err)
			}
			n++
			time.Sleep(3 * d)
		}
		if n != len(finishSteps()) {
			t.Errorf("%d events, want %d", n, len(finishSteps()))
		}
	})
}

func TestIdleTimeoutParentCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(10*time.Millisecond, cancel)
		_, err := drain(WithIdleTimeout(IdleTimeout{First: time.Hour, Between: time.Hour})(&script{attempts: [][]step{{hang}}}), ctx, &Request{})
		if errors.Is(err, ErrIdleTimeout) || KindOf(err) != ErrCanceled {
			t.Fatalf("err %v", err)
		}
	})
}

// Every stream, finished or stalled, leaves nothing behind. A bubble ends
// only when all its goroutines have, and fails if any is stuck, so a
// timer goroutine or a blocked attempt that outlived its stream fails
// here, without counting the process's other goroutines.
func TestIdleTimeoutNoLeak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wg sync.WaitGroup
		var timedOut, finished atomic.Int32
		for i := range 50 {
			wg.Go(func() {
				steps := finishSteps()
				if i%2 == 0 {
					steps = []step{ev(EventStart), hang}
				}
				_, err := drain(WithIdleTimeout(IdleTimeout{First: 5 * time.Millisecond, Between: 5 * time.Millisecond})(&script{attempts: [][]step{steps}}), context.Background(), &Request{})
				if errors.Is(err, ErrIdleTimeout) {
					timedOut.Add(1)
				} else if err == nil {
					finished.Add(1)
				}
			})
		}
		wg.Wait()
		synctest.Wait() // every goroutine but this one is blocked or gone
		if timedOut.Load() != 25 || finished.Load() != 25 {
			t.Errorf("%d timed out and %d finished, want 25 each", timedOut.Load(), finished.Load())
		}
	})
}

func TestRetryIdleCompose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const d = 50 * time.Millisecond
		// An attempt that stalls before output is retried.
		s := &script{attempts: [][]step{{ev(EventStart), hang}, finishSteps()}}
		m := Wrap(s, WithRetry(fast), WithIdleTimeout(IdleTimeout{First: d, Between: d}))
		r, err := Generate(t.Context(), m, &Request{})
		if err != nil || s.calls() != 2 || r.Finish != FinishStop {
			t.Fatalf("calls %d, err %v", s.calls(), err)
		}
		// One that stalls after output is not.
		s = &script{attempts: [][]step{{ev(EventStart), ev(EventPartStart), hang}, finishSteps()}}
		_, err = drain(Wrap(s, WithRetry(fast), WithIdleTimeout(IdleTimeout{First: d, Between: d})), t.Context(), &Request{})
		if s.calls() != 1 || !errors.Is(err, ErrIdleTimeout) {
			t.Fatalf("calls %d, err %v", s.calls(), err)
		}
	})
}

// userMW is middleware written the recommended way: a struct with Unwrap.
type userMW struct{ Model }

func (u userMW) Unwrap() Model { return u.Model }

func TestDescribe(t *testing.T) {
	s := &script{attempts: [][]step{finishSteps()}}
	want := Description{API: "fake", BaseURL: "http://fake"}
	for _, tc := range []struct {
		name string
		m    Model
		want Description
	}{
		{"direct", s, want},
		{"retry+idle", Wrap(s, WithRetry(fast), WithIdleTimeout(IdleTimeout{First: time.Second, Between: time.Second})), want},
		{"user wrapper", userMW{WithRetry(fast)(userMW{s})}, want},
		{"ModelFunc ends the walk", WithRetry(fast)(ModelFunc(s.Stream)), Description{}},
		{"nil unwrap", userMW{nil}, Description{}},
		{"nil", nil, Description{}},
	} {
		if got := Describe(tc.m); got != tc.want {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
}

// A model that yields n deltas, for per-event overhead.
func deltas(n int) Model {
	return ModelFunc(func(context.Context, *Request) iter.Seq2[Event, error] {
		return func(yield func(Event, error) bool) {
			if !yield(Event{Kind: EventStart}, nil) {
				return
			}
			for range n {
				if !yield(Event{Kind: EventTextDelta, Delta: "x"}, nil) {
					return
				}
			}
			yield(Event{Kind: EventFinish}, nil)
		}
	})
}

func BenchmarkMiddlewarePerEvent(b *testing.B) {
	const n = 1000
	for _, bc := range []struct {
		name string
		mw   []Middleware
	}{
		{"bare", nil},
		{"retry", []Middleware{WithRetry(RetryPolicy{})}},
		{"idle", []Middleware{WithIdleTimeout(IdleTimeout{First: time.Minute, Between: time.Minute})}},
		{"retry+idle", []Middleware{WithRetry(RetryPolicy{}), WithIdleTimeout(IdleTimeout{First: time.Minute, Between: time.Minute})}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			m := Wrap(deltas(n), bc.mw...)
			ctx := context.Background()
			var count int
			b.ReportAllocs()
			for b.Loop() {
				for _, err := range m.Stream(ctx, nil) {
					if err != nil {
						b.Fatal(err)
					}
					count++
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(count), "ns/event")
		})
	}
}
