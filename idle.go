package fantasy

import (
	"context"
	"errors"
	"iter"
	"sync/atomic"
	"time"
)

// ErrIdleTimeout is the Cause of the Error WithIdleTimeout returns.
var ErrIdleTimeout = errors.New("fantasy: stream idle timeout")

// IdleTimeout bounds how long a stream may be silent. Zero (or less) means
// no limit for that phase.
type IdleTimeout struct {
	// First bounds the wait from the call to the first event, which can
	// include prefill and reasoning the API does not stream.
	First time.Duration
	// Between bounds each gap after that.
	Between time.Duration
}

// WithIdleTimeout ends a stream that is silent longer than t allows. Time
// the caller spends handling an event does not count. Every event is a
// sign of life, EventStart and EventUsage included.
//
// When a budget runs out it cancels the call's context and returns an
// Error with Kind ErrTransient (a stalled connection usually is) and
// Cause ErrIdleTimeout, so WithRetry retries it if no output was yielded.
// That needs the timer inside the retries, one per attempt: with WithRetry,
// set RetryPolicy.IdleTimeout instead of using this middleware, or list
// this one after WithRetry.
//
// It relies on the model honoring ctx, as the api clients do.
// EventKeepalive counts as activity, so a model that reports the API's
// pings and SSE comments as keepalives stays alive through them. The
// first event of any kind, keepalives included, ends the First budget;
// Between governs from then on. Keepalives a model drops do not count,
// and then the budgets must cover the longest silence the model keeps.
func WithIdleTimeout(t IdleTimeout) Middleware {
	return func(m Model) Model {
		if t.First <= 0 && t.Between <= 0 {
			return m
		}
		return &idleModel{next: m, limit: t}
	}
}

type idleModel struct {
	next  Model
	limit IdleTimeout
}

func (m *idleModel) Unwrap() Model { return m.next }

func (m *idleModel) Stream(ctx context.Context, req *Request) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		seen, finished := false, false
		// fired is set before cancel, so any error the cancel causes is
		// seen with fired already true.
		var fired atomic.Bool
		var t *time.Timer
		// armed and firstArmed describe the budget the timer runs.
		var armed time.Duration
		firstArmed := false
		arm := func(d time.Duration) {
			if d <= 0 {
				return
			}
			armed, firstArmed = d, !seen
			if t == nil {
				t = time.AfterFunc(d, func() {
					fired.Store(true)
					cancel(ErrIdleTimeout)
				})
				return
			}
			t.Reset(d)
		}
		defer func() {
			if t != nil {
				t.Stop()
			}
		}()
		arm(m.limit.First)
		for ev, err := range m.next.Stream(ctx, req) {
			if fired.Load() {
				break // anything after the cancel is stale buffered data or its echo
			}
			if err != nil {
				yield(Event{}, err)
				return
			}
			seen = true
			// A failed Stop means the timer already fired: leave it, so the
			// error names the budget that ran out.
			live := t == nil || t.Stop()
			if !yield(ev, nil) {
				return
			}
			if ev.Kind == EventFinish {
				finished = true
				continue // re-arming could put an error after Finish
			}
			if live {
				arm(m.limit.Between)
			}
		}
		if fired.Load() && !finished {
			msg := "no event for " + armed.String()
			if firstArmed {
				msg = "no first event within " + armed.String()
			}
			yield(Event{}, &Error{Kind: ErrTransient, API: Describe(m.next).API, Message: msg, Cause: ErrIdleTimeout})
		}
	}
}
