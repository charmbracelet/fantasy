package jsonrepair

import (
	"testing"

	"charm.land/fantasy/v2"
)

// TestRefuseMixedBackslashes: a string with a backslash that is content
// (\s, \d) is a regex or a path, so its \b or \t is likely content too.
// Keeping those as escapes would silently turn them into control
// characters.
func TestRefuseMixedBackslashes(t *testing.T) {
	for _, in := range []string{
		`{"pattern":"\bfunc\s+\w+"}`,
		`{"path":"C:\temp\dir\new"}`,
		`{"a":"\d\n"}`, // the control escape may come second
		`{"a":"\f\d"}`,
		`{"a":"C:\Users\r"}`,
		`{'a':'\s\t'}`,
		`{"\s\t":1}`, // keys too
		`{"a":["ok","\w\b"]}`,
		`"{\"a\":\"\\s\\t\"}"`, // double encoded
	} {
		if got, ok := Repair([]byte(in)); ok {
			t.Errorf("Repair(%s) = %s, want refusal", in, got)
		}
		call := fantasy.ToolCall{ID: "1", Name: "t", Input: []byte(in), Invalid: true}
		if got, ok := Tool(t.Context(), call, nil); ok {
			t.Errorf("Tool(%s) = %s, want refusal", in, got.Input)
		}
	}
}

// TestKeepUnambiguousBackslashes: \\, \" and \/ say nothing either way,
// and control escapes are judged string by string.
func TestKeepUnambiguousBackslashes(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":"\d \\ \" \/"}`:     `{"a":"\\d \\ \" \/"}`,
		`{"re":"\d+","t":"a\nb"}`: `{"re":"\\d+","t":"a\nb"}`,
		`{"t":"a\tb\n",}`:         `{"t":"a\tb\n"}`,
	} {
		if got, ok := Repair([]byte(in)); !ok || string(got) != want {
			t.Errorf("Repair(%s) = %s, %v; want %s", in, got, ok, want)
		}
	}
}
