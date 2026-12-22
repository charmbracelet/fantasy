package object

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// TestCloseBeforeUseEndsCall: a closed stream stays closed, so a later
// Result does not send the request after all.
func TestCloseBeforeUseEndsCall(t *testing.T) {
	f := newFake(textTurn(aliceJSON))
	s := Stream[person](t.Context(), f, Call{Request: template(), Mode: ModeNative})
	s.Close()
	s.Close()
	for range s.Partial() {
		t.Error("a partial after Close")
	}
	for range s.Events() {
		t.Error("an event after Close")
	}
	res, err := s.Result()
	if res != nil || !errors.Is(err, ErrNoObject) || !errors.Is(err, context.Canceled) {
		t.Errorf("Result = %+v, %v; want a canceled *Error", res, err)
	}
	if n := len(f.Requests()); n != 0 {
		t.Errorf("sent %d requests after Close", n)
	}
}

// fenced streams reply a few bytes at a time and returns the last partial
// and the result, failing on any error.
func fenced[T any](t *testing.T, reply string, size int) (last T, res T) {
	t.Helper()
	s := Stream[T](t.Context(), newFake(streamTurn(chunks(reply, size), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeText})
	n := 0
	for v, err := range s.Partial() {
		if err != nil {
			t.Fatalf("%q by %d: partial error: %v", reply, size, err)
		}
		last, n = v, n+1
	}
	if n == 0 {
		t.Fatalf("%q by %d: no partials", reply, size)
	}
	r, err := s.Result()
	if err != nil {
		t.Fatalf("%q by %d: %v", reply, size, err)
	}
	if !r.Repaired {
		t.Errorf("%q: not marked repaired", reply)
	}
	return last, r.Object
}

// TestFencedAnyRoot: Partial and Result both see through one code fence
// around an array or a scalar, as they do around an object.
func TestFencedAnyRoot(t *testing.T) {
	for _, size := range []int{1, 2, 5, 100} {
		for _, reply := range []string{"```json\n[1,2,3]\n```", "```\n[1,2,3]\n```\n", "\n ```JSON\r\n[1,2,3]\r\n```"} {
			if p, r := fenced[[]int](t, reply, size); !slices.Equal(p, []int{1, 2, 3}) || !slices.Equal(r, []int{1, 2, 3}) {
				t.Errorf("%q: partial %v, result %v", reply, p, r)
			}
		}
		if p, r := fenced[string](t, "```json\n\"a ``` b\"\n```", size); p != "a ``` b" || r != p {
			t.Errorf("string: partial %q, result %q", p, r)
		}
		if p, r := fenced[float64](t, "```\n42\n```", size); p != 42 || r != 42 {
			t.Errorf("number: partial %v, result %v", p, r)
		}
		if p, r := fenced[*person](t, "```json\n"+aliceJSON+"\n```", size); p == nil || r == nil || *p != alice || *r != alice {
			t.Errorf("nullable object: partial %v, result %v", p, r)
		}
	}
}

// TestUnfence: only one fence that encloses a whole JSON value is removed.
func TestUnfence(t *testing.T) {
	for _, bad := range []string{
		"```json\n[1,2,\n```", "```json\n[1]\n", "[1]\n```", "```\n[1]\n```\n```\n[2]\n```",
		"```[1,\n2]\n```", "```json\n```", "```", "``````",
	} {
		if got, ok := JSONRepair(t.Context(), jsontext.Value(bad), nil); ok {
			t.Errorf("JSONRepair(%q) = %s, want refusal", bad, got)
		}
	}
}

// TestUnchangedRepairIsNotRepaired: a Repair that hands the reply back
// unchanged, as JSONRepair does a valid object, repaired nothing.
func TestUnchangedRepairIsNotRepaired(t *testing.T) {
	type event struct {
		At time.Time `json:"at"`
	}
	const reply = `{"at":"yesterday"}`
	_, err := Generate[event](t.Context(), newFake(textTurn(reply)), Call{Request: template(), Mode: ModeText})
	if e := asError(t, err); e.Repaired || strings.Contains(e.Error(), "after repair") {
		t.Errorf("Repaired = %v: %v", e.Repaired, e)
	}
	// Nor is it checked again.
	checks := 0
	d, err := newDriver(newFake(), Call{Schema: jsontext.Value(`{"type":"object"}`)})
	if err != nil {
		t.Fatal(err)
	}
	d.check = func(jsontext.Value) error {
		checks++
		if checks == 1 {
			return errors.New("not yet")
		}
		return nil
	}
	_, repaired, _, err := d.verify(t.Context(), jsontext.Value(reply), ModeText)
	if err == nil || repaired || checks != 1 {
		t.Errorf("verify: err %v, repaired %v, %d checks", err, repaired, checks)
	}
}
