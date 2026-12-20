package fantasy

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func idModel(id string) Model {
	return stream(
		Event{Kind: EventStart, Info: &ResponseInfo{ID: id}},
		Event{Kind: EventFinish, Finish: FinishStop},
	)
}

func TestDynamicModelSwapsPerCall(t *testing.T) {
	ids := []string{"a", "b"}
	resolved := 0
	m := DynamicModel(func(context.Context) (Model, error) {
		id := ids[min(resolved, len(ids)-1)]
		resolved++
		return idModel(id), nil
	})
	// Resolve runs on the Stream call itself, before the stream is read.
	seq := m.Stream(t.Context(), &Request{})
	if resolved != 1 {
		t.Fatalf("resolved %d times before reading, want 1", resolved)
	}
	// The returned sequence is the resolved model's.
	var id string
	for ev, err := range seq {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == EventStart {
			id = ev.Info.ID
		}
	}
	if id != "a" {
		t.Fatalf("first model %q", id)
	}
	r, err := Generate(t.Context(), m, &Request{})
	if err != nil || r.Info.ID != "b" || resolved != 2 {
		t.Fatalf("resolved %d, id %q, err %v", resolved, r.Info.ID, err)
	}
	if got := Describe(m); got != (Description{}) {
		t.Fatalf("Describe %+v, want zero", got)
	}
	if got := Describe(WithRetry(fast)(m)); got != (Description{}) {
		t.Fatalf("wrapped Describe %+v, want zero", got)
	}
}

func TestDynamicModelResolveErrors(t *testing.T) {
	boom := errors.New("no model today")
	m := DynamicModel(func(context.Context) (Model, error) { return nil, boom })
	events := 0
	for ev, err := range m.Stream(t.Context(), &Request{}) {
		events++
		if !errors.Is(err, boom) || ev != (Event{}) {
			t.Fatalf("got %+v, %v", ev, err)
		}
	}
	if events != 1 {
		t.Fatalf("%d events, want 1 error", events)
	}
	m = DynamicModel(func(context.Context) (Model, error) { return nil, nil })
	for _, err := range m.Stream(t.Context(), &Request{}) {
		if err == nil || !strings.Contains(err.Error(), "nil Model") {
			t.Fatalf("nil model error %v", err)
		}
	}
}

// WithRetry calls Stream again for each attempt, so a DynamicModel can
// pick a different model on the retry.
func TestDynamicModelWithRetry(t *testing.T) {
	first := &script{attempts: [][]step{{kindErr(ErrOverloaded)}}}
	second := &script{attempts: [][]step{finishSteps()}}
	var resolved int
	dyn := DynamicModel(func(context.Context) (Model, error) {
		resolved++
		if resolved == 1 {
			return first, nil
		}
		return second, nil
	})
	if _, err := drain(WithRetry(fast)(dyn), t.Context(), &Request{}); err != nil {
		t.Fatalf("retry on swapped model: %v", err)
	}
	if resolved != 2 || first.calls() != 1 || second.calls() != 1 {
		t.Fatalf("resolved %d, calls %d/%d", resolved, first.calls(), second.calls())
	}

	// When the swapped model fails too, the error is a RetryError
	// wrapping that attempt's error.
	first = &script{attempts: [][]step{{kindErr(ErrOverloaded)}}}
	denied := &Error{Kind: ErrAuth, API: "second", Message: "bad key"}
	second = &script{attempts: [][]step{{fail(denied)}}}
	resolved = 0
	dyn = DynamicModel(func(context.Context) (Model, error) {
		resolved++
		if resolved == 1 {
			return first, nil
		}
		return second, nil
	})
	var re *RetryError
	_, err := drain(WithRetry(fast)(dyn), t.Context(), &Request{})
	if !errors.As(err, &re) || re.Attempts != 2 || !errors.Is(err, denied) || KindOf(err) != ErrAuth {
		t.Fatalf("got %v", err)
	}
	if resolved != 2 || first.calls() != 1 || second.calls() != 1 {
		t.Fatalf("resolved %d, calls %d/%d", resolved, first.calls(), second.calls())
	}
}
