package fantasy

import "testing"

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
