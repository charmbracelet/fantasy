package fantasy

import (
	"context"
	"fmt"
	"iter"
	"math/rand/v2"
	"slices"
	"time"
)

// RetryPolicy configures WithRetry. The zero value is usable.
type RetryPolicy struct {
	// Attempts caps calls to the model, the first included; 0 means 4.
	Attempts int
	// Delay is the wait before the first retry, doubled for each later
	// one, with jitter; 0 means 1s.
	Delay time.Duration
	// MaxDelay caps every wait; 0 means 1m. When an error's RetryAfter is
	// longer, the default policy returns the error instead of waiting
	// that long or retrying sooner than the server asked.
	MaxDelay time.Duration
	// IdleTimeout, when not zero, ends an attempt that goes silent, which
	// is then retried like any ErrTransient: each attempt gets its own
	// timer, as WithIdleTimeout under WithRetry would give it.
	IdleTimeout IdleTimeout
	// OnRetry, if set, decides every retry: it returns the request for
	// the next attempt (r.Request, or an edited copy; never edit
	// r.Request in place, the caller owns it), or nil to stop and return
	// r.Err. It runs for every failure before output, retryable or not,
	// while attempts remain and ctx is live. Nil means: retry r.Request
	// when r.Retryable.
	OnRetry func(ctx context.Context, r Retry) *Request
}

// Retry describes an attempt that failed before yielding any event.
type Retry struct {
	Request *Request // the request that failed
	Err     error
	Attempt int // attempts made so far, starting at 1
	// Retryable reports whether the default policy would retry: Err is a
	// RateLimit, Overloaded or Transient Error whose RetryAfter fits
	// MaxDelay.
	Retryable bool
	// Delay is how long WithRetry waits before the next attempt if
	// OnRetry returns a request. A RetryAfter on Err is always honored,
	// even past MaxDelay (where Retryable is false, so a hook that
	// insists still waits what the server asked, and can see it to
	// veto). Otherwise it is jittered backoff for retryable kinds, and 0
	// for the rest, so a request OnRetry repairs (say, without rejected
	// reasoning) goes out at once.
	Delay time.Duration
	// Usage is what the failed attempt reported before failing, merged
	// (input tokens from message_start, say); zero if nothing. It never
	// reaches the stream, so accounting that wants it must take it here.
	Usage Usage
}

// RetryError is the error WithRetry returns when retries happened and the
// last attempt failed. Attempts counts every call made, the first
// included; Err is the last attempt's error. Unwrap returns Err, so
// KindOf, errors.Is and errors.As still see the underlying error. With a
// single attempt the error is returned bare, not wrapped.
type RetryError struct {
	Attempts int
	Err      error
}

func (e *RetryError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("failed after %d attempts", e.Attempts)
	}
	return fmt.Sprintf("failed after %d attempts: %v", e.Attempts, e.Err)
}

func (e *RetryError) Unwrap() error { return e.Err }

// WithRetry retries failed calls, but only before output: once a part
// starts (or Finish arrives), a later error ends the stream as is, so
// callers never see a response restart. Until then EventStart and
// EventUsage, which carry no output, are held back and then delivered
// as EventStart followed by one EventUsage holding their Merge; an
// attempt that fails meanwhile is discarded with them. This matters
// because APIs send both as soon as the response opens (message_start,
// the first chat chunk) and can still report overload or a rejected
// request after that. EventKeepalive is passed on as it comes, since it
// is neither output nor part of the response. When retries happened, the
// last error is returned wrapped in *RetryError (Unwrap exposes it, so
// KindOf and RetryAfter still work); a single attempt returns it bare.
//
// A stream that ends before output with neither an error nor EventFinish is
// a failed attempt too: an ErrTransient Error wrapping ErrNoFinish.
//
// It never retries after output, whatever the hook says: a refusal
// (EventFinish with FinishContentFilter) or an error mid-response has
// already reached the caller, so redoing the step is the app's call.
//
// To retry stalled attempts too, set RetryPolicy.IdleTimeout.
func WithRetry(p RetryPolicy) Middleware {
	if p.Attempts <= 0 {
		p.Attempts = 4
	}
	if p.Delay <= 0 {
		p.Delay = time.Second
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = time.Minute
	}
	idle := WithIdleTimeout(p.IdleTimeout)
	return func(m Model) Model { return &retryModel{next: idle(m), p: p} }
}

type retryModel struct {
	next Model
	p    RetryPolicy
}

func (m *retryModel) Unwrap() Model { return m.next }

func (m *retryModel) Stream(ctx context.Context, req *Request) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		for n := 1; ; n++ {
			usage, err := attempt(ctx, m.next, req, yield)
			if err == nil {
				return
			}
			next, wait := m.decide(ctx, Retry{Request: req, Err: err, Attempt: n, Usage: usage})
			if next == nil {
				if n > 1 {
					err = &RetryError{Attempts: n, Err: err}
				}
				yield(Event{}, err)
				return
			}
			if !sleep(ctx, wait) {
				// Typed, so KindOf says canceled even for a custom cause.
				yield(Event{}, &Error{Kind: ErrCanceled, API: Describe(m.next).API, Message: "canceled while waiting to retry", Cause: context.Cause(ctx)})
				return
			}
			req = next
		}
	}
}

// attempt forwards one call to m and returns its error only when it failed
// before output, i.e. when another call, to m again (WithRetry) or to a
// different model (Fallback), is still invisible, with the usage it held
// back.
func attempt(ctx context.Context, m Model, req *Request, yield func(Event, error) bool) (Usage, error) {
	var h held
	started := false
	for ev, err := range m.Stream(ctx, req) {
		if err != nil {
			if !started {
				return h.usage, err
			}
			yield(Event{}, err)
			return Usage{}, nil
		}
		if !started {
			if ev.Kind == EventKeepalive {
				// Not output, and not worth holding: pass it on so an
				// idle timer outside sees the connection is alive.
				if !yield(ev, nil) {
					return Usage{}, nil
				}
				continue
			}
			if h.hold(ev) {
				continue
			}
			started = true
			if !h.flush(yield) {
				return Usage{}, nil
			}
		}
		if !yield(ev, nil) {
			return Usage{}, nil
		}
	}
	if !started {
		// Nothing came but perhaps a start and usage, with no error and no
		// finish: the call failed, and another can still answer it.
		return h.usage, &Error{Kind: ErrTransient, API: Describe(m).API, Message: "stream ended without finish", Cause: ErrNoFinish}
	}
	return Usage{}, nil
}

// Fallback returns a Model that sends each request to the first of models
// and, when that call fails before output, to the next, until one answers.
// Any failure moves on, since another model may well take what one refuses
// (a context overflow, a missing model), except when ctx has ended: then
// the error is returned at once. A stream that ends before output without
// EventFinish has failed too (ErrNoFinish). Once a part starts, a later error ends
// the stream as is, by the same rule as WithRetry, so callers never see a
// response restart; what a failed model reported before output, usage
// included, is dropped.
//
// It never waits: a failed model's RetryAfter says nothing about the next
// model. The error of the last model is returned bare. Wrap a model in
// WithRetry to retry it before moving on, in WithIdleTimeout to move on
// when it goes silent, and in At to give it its own Request.Model:
//
//	fantasy.Fallback(fantasy.At(claude, "claude-sonnet-4-5"), fantasy.At(gpt, "gpt-5"))
//
// Nil models are ignored; with none left every call fails with an
// ErrInvalidRequest Error. Unwrap returns the first model, so Describe and
// NewEncodeCache answer for it whichever model ends up replying.
func Fallback(models ...Model) Model {
	return &fallbackModel{slices.DeleteFunc(slices.Clone(models), func(m Model) bool { return m == nil })}
}

type fallbackModel struct{ models []Model }

func (f *fallbackModel) Unwrap() Model {
	if len(f.models) == 0 {
		return nil
	}
	return f.models[0]
}

func (f *fallbackModel) Stream(ctx context.Context, req *Request) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		var err error = &Error{Kind: ErrInvalidRequest, Message: "Fallback has no models"}
		for _, m := range f.models {
			if _, err = attempt(ctx, m, req, yield); err == nil {
				return
			}
			if ctx.Err() != nil {
				break
			}
		}
		yield(Event{}, err)
	}
}

// held is what an attempt has received but not yet passed on. Usage is
// merged into a copy rather than kept as events, so nothing the model
// yielded is aliased after it moved on.
type held struct {
	start    Event
	usage    Usage
	hasStart bool
	hasUsage bool
}

// hold keeps ev if it carries no output, and reports whether it did.
func (h *held) hold(ev Event) bool {
	switch ev.Kind {
	case EventStart:
		// A second start replaces the response, but what the first one
		// reported was still spent, so its usage stays.
		h.start, h.hasStart = ev, true
	case EventUsage:
		if ev.Usage != nil {
			h.usage, h.hasUsage = h.usage.Merge(*ev.Usage), true
		}
	default:
		return false
	}
	return true
}

func (h *held) flush(yield func(Event, error) bool) bool {
	if h.hasStart && !yield(h.start, nil) {
		return false
	}
	if h.hasUsage {
		u := h.usage
		return yield(Event{Kind: EventUsage, Usage: &u}, nil)
	}
	return true
}

// decide returns the next request and the wait before it, or nil.
func (m *retryModel) decide(ctx context.Context, r Retry) (*Request, time.Duration) {
	if r.Attempt >= m.p.Attempts || ctx.Err() != nil {
		return nil, 0
	}
	if e, ok := kindError(r.Err); ok {
		r.Delay = max(e.RetryAfter, 0)
		if e.Retryable() {
			if r.Delay == 0 {
				r.Delay = backoff(m.p.Delay, m.p.MaxDelay, r.Attempt)
			}
			r.Retryable = r.Delay <= m.p.MaxDelay
		}
	}
	if m.p.OnRetry != nil {
		return m.p.OnRetry(ctx, r), r.Delay
	}
	if r.Retryable {
		return r.Request, r.Delay
	}
	return nil, 0
}

// backoff doubles base per retry up to limit, then picks uniformly from
// its upper half: spread out so clients that failed together do not retry
// together, but never much shorter than planned.
func backoff(base, limit time.Duration, retry int) time.Duration {
	d := base
	for i := 1; i < retry && d < limit; i++ {
		d *= 2
	}
	d = min(d, limit)
	return d/2 + rand.N(d/2+1) //nolint:gosec // jitter needs no secure randomness
}

// sleep waits d unless ctx ends first, and reports whether ctx is live.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
