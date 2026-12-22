package jsonr

import (
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"
)

// TestHasDuplicateNamesBadInput: a value the walker cannot read ends the
// walk and is refused, rather than looping on the same error or passing as
// free of duplicates; invalid UTF-8, which the encoders write, is no error.
func TestHasDuplicateNamesBadInput(t *testing.T) {
	deep := strings.Repeat("[", 10_001) + strings.Repeat("]", 10_001)
	for in, want := range map[string]bool{
		`["\ud800"]`:                   false,
		"[\"\xff\"]":                   false,
		`{"b":"\ud800","role":"user"}`: false,
		`{"b":"\ud800","role":"user","role":"admin"}`: true,
		"{\"b\":\"\xff\",\"role\":1,\"role\":2}":      true,
		`{"a":["\ud800",{"x":1,"x":2}]}`:              true,
		`[tru]`:                                       true,
		`[1.]`:                                        true,
		`{"a":tru}`:                                   true,
		`{"a" 1}`:                                     true,
		`{1:2}`:                                       true,
		`[1`:                                          true,
		`{"a":1`:                                      true,
		`{"a":1}}`:                                    true,
		`{"a":1} {"b":1,"b":2}`:                       true,
		`x`:                                           true,
		``:                                            true,
		deep:                                          true,
	} {
		got := make(chan bool, 1)
		go func() { got <- HasDuplicateNames(jsontext.Value(in)) }()
		name := in[:min(len(in), 50)]
		select {
		case g := <-got:
			if g != want {
				t.Errorf("%q: got %v, want %v", name, g, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%q: HasDuplicateNames does not return", name)
		}
	}
}
