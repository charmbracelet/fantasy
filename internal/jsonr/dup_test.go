package jsonr

import (
	"encoding/json/jsontext"
	"testing"
)

func TestHasDuplicateNames(t *testing.T) {
	for in, want := range map[string]bool{
		`{"a":1,"b":2}`:                 false,
		`{"a":1,"a":2}`:                 true,
		`{"a":{"b":[1,{"c":1,"c":2}]}}`: true,
		`[{"":{},"":false}]`:            true,
		`"a b"`:                         false,
		`null`:                          false,
		`[]`:                            false,
	} {
		if got := HasDuplicateNames(jsontext.Value(in)); got != want {
			t.Errorf("%s: got %v, want %v", in, got, want)
		}
	}
}
