package jsonw

import (
	"encoding/json/jsontext"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAppendQuote(t *testing.T) {
	for _, s := range []string{"", "plain ascii text, long enough for words", "a\"b\\c\n\t\r\b\f\x00\x1f\x7f",
		"<html>&amp;</html>", "héllo wörld ☃ 𝄞", "bad \xff\xfe utf8 \xe2\x82", "\u2028\u2029", strings.Repeat("x", 15) + "\"" + strings.Repeat("y", 9)} {
		checkQuote(t, s)
	}
}

func checkQuote(t *testing.T, s string) {
	t.Helper()
	got := AppendQuote(nil, s)
	want, _ := jsontext.AppendQuote(nil, s)
	if string(got) != string(want) {
		t.Fatalf("%q:\n got %s\nwant %s", s, got, want)
	}
}

func FuzzAppendQuote(f *testing.F) {
	f.Add("a\"b\\c\n\x00 \xff ☃ \u2028 " + strings.Repeat("clean run ", 3))
	f.Add(strings.Repeat("\x1f", 9))
	f.Fuzz(func(t *testing.T, s string) {
		checkQuote(t, s)
		if q := AppendQuote(nil, s); !utf8.Valid(q) || !jsontext.Value(q).IsValid() {
			t.Fatalf("invalid output %q", q)
		}
	})
}
