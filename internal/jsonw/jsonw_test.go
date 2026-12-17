package jsonw

import (
	"bytes"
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

func TestRaw(t *testing.T) {
	for in, want := range map[string]string{
		`{ "a" : [ 1 , 2.0 ] }`:    `{"a":[1,2.0]}`,
		`"\u0041\/\u00e9"`:         `"A/é"`,
		"\"bad \xff\"":             "\"bad \uFFFD\"",
		`{"a":1,"a":2}`:            `{"a":1,"a":2}`,
		"\"\xff\xff\xff\xff\xff\"": "\"\uFFFD\uFFFD\uFFFD\uFFFD\uFFFD\"", // grows in place
	} {
		e := Enc{B: append(make([]byte, 0, 4), "x"...)}
		e.Raw(jsontext.Value(in))
		if e.Err != nil || string(e.B) != "x"+want {
			t.Errorf("%q: %q %v", in, e.B, e.Err)
		}
	}
	for _, in := range []string{`{`, `1 2`, ``, `nul`} {
		e := Enc{B: []byte("x")}
		e.Raw(jsontext.Value(in))
		if e.Err != ErrBadRaw || string(e.B) != "x" {
			t.Errorf("%q: %q %v", in, e.B, e.Err)
		}
	}
}

func TestObjEmptyExtraIsNull(t *testing.T) {
	var e Enc
	o := e.Object(map[string]jsontext.Value{"b": nil, "a": jsontext.Value(" 1 ")})
	o.Int("a", 2)
	o.StrAlways("c", "x")
	o.End()
	if string(e.B) != `{"c":"x","a":1,"b":null}` || e.Err != nil {
		t.Fatalf("%s %v", e.B, e.Err)
	}
}

// FuzzRaw checks Raw against jsontext.Value.Compact with canonical
// strings, which it reimplements to avoid linking jsontext's encoder.
func FuzzRaw(f *testing.F) {
	for _, s := range []string{`{ "a" : [ 1 , 2.0 , -0, 1e2 ] , "b":{} }`, `"\u0041\/\u00e9\ud83d\ude00"`,
		"\"bad \xff\"", `{"a":1,"a":2}`, `"\ud800x"`, `[ ]`, ` null `, `1 2`, `{`, `"\u0000\u007f"`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		want := jsontext.Value(bytes.Clone(in))
		wantErr := want.Compact(jsontext.PreserveRawStrings(false))
		e := Enc{B: []byte("x")}
		e.Raw(in)
		if (wantErr == nil) != (e.Err == nil) {
			t.Fatalf("%q: err %v, Compact err %v", in, e.Err, wantErr)
		}
		if wantErr == nil && string(e.B) != "x"+string(want) {
			t.Fatalf("%q:\n got %q\nwant %q", in, e.B[1:], want)
		}
		if wantErr != nil && string(e.B) != "x" {
			t.Fatalf("%q: partial output %q", in, e.B)
		}
	})
}
