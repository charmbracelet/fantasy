package object

import (
	"context"
	"errors"
	"iter"
	"testing"

	"charm.land/fantasy/v2"
)

func TestErrTruncatedIsFantasys(t *testing.T) {
	m := newFake(streamTurn([]string{`{"name":"Al`}, "", fantasy.FinishLength))
	_, err := Generate[person](t.Context(), m, Call{Request: template(), Mode: ModeNative})
	if !errors.Is(err, fantasy.ErrTruncated) || !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v", err)
	}
}

// A model that restarts its response (a second EventStart) after output
// starts the partials over and is billed for both responses.
func TestStreamRestartWithinAttempt(t *testing.T) {
	model := fantasy.ModelFunc(func(context.Context, *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		return func(yield func(fantasy.Event, error) bool) {
			u := usage1
			text := fantasy.TextPart(aliceJSON)
			for _, ev := range []fantasy.Event{
				{Kind: fantasy.EventStart},
				{Kind: fantasy.EventUsage, Usage: &u},
				{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
				{Kind: fantasy.EventTextDelta, Delta: `{"name":"Bob","age":`},
				{Kind: fantasy.EventStart},
				{Kind: fantasy.EventUsage, Usage: &u},
				{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
				{Kind: fantasy.EventTextDelta, Delta: aliceJSON},
				{Kind: fantasy.EventPartEnd, Part: &text},
				{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
			} {
				if !yield(ev, nil) {
					return
				}
			}
		}
	})
	c := Call{Request: template(), Mode: ModeNative}
	s := Stream[person](t.Context(), model, c)
	var last person
	for p, err := range s.Partial() {
		if err != nil {
			t.Fatal(err)
		}
		last = p
	}
	res, err := s.Result()
	if err != nil {
		t.Fatal(err)
	}
	if last != alice || res.Object != alice || res.Usage != sum(2) {
		t.Fatalf("last partial %+v, result %+v", last, res)
	}
	res, err = Generate[person](t.Context(), model, c)
	if err != nil || res.Usage != sum(2) {
		t.Fatalf("Generate: %+v, %v", res, err)
	}
}
