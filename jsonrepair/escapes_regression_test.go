package jsonrepair

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestRepairJSONPreservesValidEscapedStrings pins the valid-JSON property from
// issue #377: repairing a document that already parses must decode to the same
// value. In these inputs a string ends with a decoded backslash or contains an
// escaped quote, which used to consume the real closing quote as content.
func TestRepairJSONPreservesValidEscapedStrings(t *testing.T) {
	cases := []string{
		`{"a": "val\\"}`,
		`{"a":"val\\\\"}`,
		`{"a": "x\\\\b"}`,
		`[{"a": "\\"}]`,
		`{"a": "\\"}`,
		`{"a":"ends \\\\"}`,
		`{"cmd": "grep -r 'x' src\\"}`,
		`{"\"": "x"}`,
		`["\""]`,
	}
	for _, input := range cases {
		t.Run(input, func(t *testing.T) {
			var want, got any
			if err := json.Unmarshal([]byte(input), &want); err != nil {
				t.Fatal(err)
			}
			repaired, err := RepairJSON(input)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(repaired), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("RepairJSON(%q) = %q; decoded got %#v, want %#v", input, repaired, got, want)
			}
		})
	}
}

func TestRepairJSONStandardEscapes(t *testing.T) {
	cases := []string{
		`{"text":"page\fbreak"}`,
		`{"text":"https:\/\/example.com\/path"}`,
		`{"\f":"value"}`,
		`["\f", "\/", "\b", "\t", "\n", "\r"]`,
	}
	for _, input := range cases {
		t.Run(input, func(t *testing.T) {
			var want, got any
			if err := json.Unmarshal([]byte(input), &want); err != nil {
				t.Fatal(err)
			}
			repaired, err := RepairJSON(input)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(repaired), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("RepairJSON(%q) = %q; decoded got %#v, want %#v", input, repaired, got, want)
			}
		})
	}
}
