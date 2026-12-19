package jsonref

import (
	"testing"
)

func TestWholeNumbers(t *testing.T) {
	for in, want := range map[string]string{
		`{"index":0.0}`:            `{"index":0}`,
		`[1e3,10.00,-2.5e1,"0.0"]`: `[1000,10,-25,"0.0"]`,
		`{"a":true,"b":null}`:      `{"a":true,"b":null}`,
	} {
		got, err := WholeNumbers([]byte(in))
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if string(got) != want {
			t.Fatalf("%s: got %s, want %s", in, got, want)
		}
	}
	if _, err := WholeNumbers([]byte(`{"index":0.5}`)); err != ErrFraction {
		t.Fatalf("fraction: %v", err)
	}
}
