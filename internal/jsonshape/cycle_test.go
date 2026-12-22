package jsonshape_test

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"charm.land/fantasy/v2/internal/jsonshape"
	"charm.land/fantasy/v2/schema"
)

// A cycle of 50 types, linked alternately by []*T and *T.
type (
	c00 struct {
		Next []*c01 `json:"next"`
	}
	c01 struct {
		Next *c02 `json:"next"`
	}
	c02 struct {
		Next []*c03 `json:"next"`
	}
	c03 struct {
		Next *c04 `json:"next"`
	}
	c04 struct {
		Next []*c05 `json:"next"`
	}
	c05 struct {
		Next *c06 `json:"next"`
	}
	c06 struct {
		Next []*c07 `json:"next"`
	}
	c07 struct {
		Next *c08 `json:"next"`
	}
	c08 struct {
		Next []*c09 `json:"next"`
	}
	c09 struct {
		Next *c10 `json:"next"`
	}
	c10 struct {
		Next []*c11 `json:"next"`
	}
	c11 struct {
		Next *c12 `json:"next"`
	}
	c12 struct {
		Next []*c13 `json:"next"`
	}
	c13 struct {
		Next *c14 `json:"next"`
	}
	c14 struct {
		Next []*c15 `json:"next"`
	}
	c15 struct {
		Next *c16 `json:"next"`
	}
	c16 struct {
		Next []*c17 `json:"next"`
	}
	c17 struct {
		Next *c18 `json:"next"`
	}
	c18 struct {
		Next []*c19 `json:"next"`
	}
	c19 struct {
		Next *c20 `json:"next"`
	}
	c20 struct {
		Next []*c21 `json:"next"`
	}
	c21 struct {
		Next *c22 `json:"next"`
	}
	c22 struct {
		Next []*c23 `json:"next"`
	}
	c23 struct {
		Next *c24 `json:"next"`
	}
	c24 struct {
		Next []*c25 `json:"next"`
	}
	c25 struct {
		Next *c26 `json:"next"`
	}
	c26 struct {
		Next []*c27 `json:"next"`
	}
	c27 struct {
		Next *c28 `json:"next"`
	}
	c28 struct {
		Next []*c29 `json:"next"`
	}
	c29 struct {
		Next *c30 `json:"next"`
	}
	c30 struct {
		Next []*c31 `json:"next"`
	}
	c31 struct {
		Next *c32 `json:"next"`
	}
	c32 struct {
		Next []*c33 `json:"next"`
	}
	c33 struct {
		Next *c34 `json:"next"`
	}
	c34 struct {
		Next []*c35 `json:"next"`
	}
	c35 struct {
		Next *c36 `json:"next"`
	}
	c36 struct {
		Next []*c37 `json:"next"`
	}
	c37 struct {
		Next *c38 `json:"next"`
	}
	c38 struct {
		Next []*c39 `json:"next"`
	}
	c39 struct {
		Next *c40 `json:"next"`
	}
	c40 struct {
		Next []*c41 `json:"next"`
	}
	c41 struct {
		Next *c42 `json:"next"`
	}
	c42 struct {
		Next []*c43 `json:"next"`
	}
	c43 struct {
		Next *c44 `json:"next"`
	}
	c44 struct {
		Next []*c45 `json:"next"`
	}
	c45 struct {
		Next *c46 `json:"next"`
	}
	c46 struct {
		Next []*c47 `json:"next"`
	}
	c47 struct {
		Next *c48 `json:"next"`
	}
	c48 struct {
		Next []*c49 `json:"next"`
	}
	c49 struct {
		Next *c00 `json:"next"`
	}
)

// TestLongRecursiveCycle: the depth limit is for literal nesting, not for
// the length of a chain of $refs, which schema.For writes flat.
func TestLongRecursiveCycle(t *testing.T) {
	sh, err := jsonshape.Parse(schema.For[c00]())
	if err != nil {
		t.Fatal(err)
	}
	// value goes 49 links down the cycle and ends in leaf.
	value := func(leaf string) jsontext.Value {
		var open, end strings.Builder
		for i := range 49 {
			if i%2 == 0 {
				open.WriteString(`{"next":[`)
			} else {
				open.WriteString(`{"next":`)
			}
			if j := 48 - i; j%2 == 0 {
				end.WriteString(`]}`)
			} else {
				end.WriteString(`}`)
			}
		}
		return jsontext.Value(open.String() + leaf + end.String())
	}
	if err := sh.Check(value(`{"next":null}`), "input"); err != nil {
		t.Errorf("valid value: %v", err)
	}
	if err := sh.Check(value(`{"nope":null}`), "input"); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("unknown member at the end of the cycle: %v", err)
	}
}
