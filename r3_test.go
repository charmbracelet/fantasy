package fantasy

import (
	"context"
	"testing"
)

// A second EventStart before output was taken for output, so the failure
// after it was not retried, unlike in the WriteStream of the api packages.
func TestRetryAfterSecondStart(t *testing.T) {
	s := &script{attempts: [][]step{{ev(EventStart), ev(EventStart), kindErr(ErrOverloaded)}, finishSteps()}}
	kinds, err := drain(WithRetry(fast)(s), t.Context(), &Request{})
	if err != nil || s.calls() != 2 {
		t.Fatalf("%d calls, %v", s.calls(), err)
	}
	if len(kinds) != len(finishSteps()) || kinds[0] != EventStart {
		t.Fatalf("events %v", kinds)
	}
}

// What a response reported before a second EventStart replaced it was still
// spent, so Retry.Usage keeps it.
func TestRetryUsageAcrossSecondStart(t *testing.T) {
	use := func(u Usage) step { return step{ev: Event{Kind: EventUsage, Usage: &u}} }
	s := &script{attempts: [][]step{{
		ev(EventStart), use(Usage{InputTokens: 7, OutputTokens: 1}),
		ev(EventStart), use(Usage{OutputTokens: 3}),
		kindErr(ErrOverloaded),
	}, finishSteps()}}
	var got []Usage
	p := fast
	p.OnRetry = func(_ context.Context, r Retry) *Request {
		got = append(got, r.Usage)
		return r.Request
	}
	if _, err := drain(WithRetry(p)(s), t.Context(), &Request{}); err != nil {
		t.Fatal(err)
	}
	if want := (Usage{InputTokens: 7, OutputTokens: 3}); len(got) != 1 || got[0] != want {
		t.Errorf("usage %+v, want %+v", got, want)
	}
}
