package reqdec

import (
	"bytes"
	"encoding/json/jsontext"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// TestWithDepthCap: an object nested past MaxDepth is refused with
// ErrInvalidRequest instead of growing the stack without limit, and the
// decoder's depth comes back down after the walk.
func TestWithDepthCap(t *testing.T) {
	deep := `{"a":` + strings.Repeat(`{"b":`, 200) + `1` + strings.Repeat(`}`, 200) + `}`
	d := &Decoder{API: "test"}
	var walk func(v jsontext.Value)
	walk = func(v jsontext.Value) {
		d.With("x", v, func(name string) {
			val := d.Raw()
			if val.Kind() == '{' {
				walk(val)
			}
		}, true)
	}
	walk(jsontext.Value(deep))
	if d.Err == nil || d.Err.Kind != fantasy.ErrInvalidRequest {
		t.Fatalf("got %v, want ErrInvalidRequest", d.Err)
	}
	if d.depth != 0 {
		t.Errorf("depth left at %d after the walk", d.depth)
	}
}

// TestListDepthCap: List counts toward the same bound.
func TestListDepthCap(t *testing.T) {
	deep := `[` + strings.Repeat(`[`, 200) + `1` + strings.Repeat(`]`, 200) + `]`
	d := &Decoder{API: "test"}
	var walk func(v jsontext.Value)
	walk = func(v jsontext.Value) {
		d.List("x", v, func(where string, item jsontext.Value) {
			if item.Kind() == '[' {
				walk(item)
			}
		})
	}
	walk(jsontext.Value(deep))
	if d.Err == nil || d.Err.Kind != fantasy.ErrInvalidRequest {
		t.Fatalf("got %v, want ErrInvalidRequest", d.Err)
	}
}

// TestBooleanNotShared: two boolean reads must not alias one variable, or a
// caller that keeps both (or reads them from two goroutines) could flip the
// first by writing the second.
func TestBooleanNotShared(t *testing.T) {
	d := &Decoder{API: "test", D: jsontext.NewDecoder(bytes.NewReader([]byte(`[true,false,true]`)))}
	d.D.ReadToken()
	a := d.Boolean("a")
	b := d.Boolean("b")
	if a == nil || b == nil || *a != true || *b != false {
		t.Fatalf("booleans %v %v", a, b)
	}
	*a = false
	if again := d.Boolean("c"); again == nil || *again != true {
		t.Fatalf("a write through an earlier *bool changed a later read: %v", again)
	}
}

// TestStrictStateLastNotShared is TestBooleanNotShared for StrictState.Last.
func TestStrictStateLastNotShared(t *testing.T) {
	s := StrictState{Seen: true, State: StrictTrue}
	p, ok := s.Last()
	if !ok || p == nil || *p != true {
		t.Fatalf("Last = %v %v", p, ok)
	}
	*p = false
	if q, ok := s.Last(); !ok || q == nil || *q != true {
		t.Fatalf("a write through an earlier *bool changed a later read: %v %v", q, ok)
	}
}
