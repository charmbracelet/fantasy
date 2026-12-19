package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
)

// value consumes exactly one value and checks nothing follows it: the
// scanner's whole-input entry point, used only by the tests.
func (s *scanner) value(b []byte) error {
	s.reset(b)
	if s.peek() == 0 {
		s.fail(errSyntax)
	}
	s.skip()
	return s.end()
}

// TestScannerSyntax pins the cases from the security review: the scanner
// must accept exactly what jsontext accepts.
func TestScannerSyntax(t *testing.T) {
	cases := []string{
		// numbers
		`-`, `01`, `-01`, `1.`, `1e`, `1e+`, `1..0`, `1+e2`, `--1`, `1E++2`, `+1`, `.5`, `0x1`, `1.5.2`,
		`0`, `-0`, `0.5`, `-0.5e-3`, `1E+2`, `10e10`, `123456789012345678901234567890`,
		`[-]`, `[01]`, `{"a":1.}`, `{"a":[{"b":1e}]}`, `{"a":{"b":--1}}`,
		// escapes and control bytes, in values, names and skipped values
		`"\x"`, `"\u12xz"`, `"\u12"`, `"\`, `"\uD800"`, `"\uDC00"`, `"\uD800\u0041"`, `"\uD83D\uDE00"`, `"\/"`,
		`{"x":"\x"}`, `{"x":["\u12xz"]}`, `{"\q":1}`, "{\"a\tb\":1}", "\"a\tb\"", "\"\x00\"", "\"\x01\"", "\"\x1f\"", "\"\x7f\"",
		"{\"x\":\"a\nb\"}",
		// trailing bytes
		"{}\x00garbage", "{} \t\x00{}", "{} ", "{}\n", "{}x", "{} {}", "\x00", "",
		// literals
		`tru`, `truex`, `nul`, `[true,false,null]`, `{"a":nulls}`,
		// invalid UTF-8 is allowed, as with AllowInvalidUTF8
		"\"\xff\"", "{\"\xff\":1}", "{\"a\":\"\xed\xa0\x80\"}",
		// structure
		`{"a":1,}`, `[1,]`, `{"a" 1}`, `{,}`, `[,1]`, `{"a":1 "b":2}`, `{"a":1}}`,
	}
	for _, c := range cases {
		var s scanner
		err := s.value([]byte(c))
		if valid := jsontext.Value(c).IsValid(lenient...); valid != (err == nil) {
			t.Errorf("%q: scanner err=%v, jsontext valid=%v", c, err, valid)
		}
	}
}

// TestScannerStrings checks unescaping and repair against jsontext.
func TestScannerStrings(t *testing.T) {
	for _, c := range []string{`"\uD800"`, `"\uDC00x"`, `"\uD800\u0041"`, `"\uD83D\uDE00"`, `"a\u00e9\n"`, "\"\xff\\n\xfe\"", "\"\xed\xa0\x80\""} {
		checkString(t, []byte(c))
	}
	// Names are repaired the same way, escaped or not.
	var d ChunkDecoder
	d.KeepExtra = true
	var c Chunk
	if err := d.Decode([]byte("{\"\xff\":1,\"a\\uD800\":2,\"\xfe\\n\":3}"), &c); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"\uFFFD", "a\uFFFD", "\uFFFD\n"} {
		if c.Extra[k] == nil {
			t.Errorf("missing extra %q in %q", k, c.Extra)
		}
	}
}

func checkString(t *testing.T, b []byte) {
	t.Helper()
	var want string
	werr := json.Unmarshal(b, &want, lenient...)
	var s scanner
	s.reset(b)
	got, ok := s.unquoted()
	if err := s.end(); (werr == nil) != (ok && err == nil) {
		t.Fatalf("%q: scanner ok=%v err=%v, jsontext err=%v", b, ok, err, werr)
	}
	if werr == nil && string(got) != want {
		t.Fatalf("%q: got %q, want %q", b, got, want)
	}
}

func TestScannerDepth(t *testing.T) {
	var s scanner
	deep := strings.Repeat("[", maxDepth+1) + strings.Repeat("]", maxDepth+1)
	if err := s.value([]byte(deep)); !errors.Is(err, errDepth) {
		t.Fatalf("got %v", err)
	}
	ok := strings.Repeat("[", maxDepth) + strings.Repeat("]", maxDepth)
	if err := s.value([]byte(ok)); err != nil {
		t.Fatal(err)
	}
}

// FuzzScanner holds the lexer to jsontext: same accept/reject decision for
// any value, the whole value consumed, and strings decoded identically.
func FuzzScanner(f *testing.F) {
	for _, c := range []string{`{"a":[1,-0.5e+3,true,null,"x\u00e9"]}`, `"\uD800\uDC00"`, `-01`, "\"\x01\"", "{}\x00", `[1e5,{"":{}}]`} {
		f.Add([]byte(c))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		var s scanner
		err := s.value(b)
		if errors.Is(err, errDepth) {
			return
		}
		if valid := jsontext.Value(b).IsValid(lenient...); valid != (err == nil) {
			t.Fatalf("%q: scanner err=%v, jsontext valid=%v", b, err, valid)
		}
		if err != nil {
			return
		}
		s.reset(b)
		if raw := s.skip(); !bytes.Equal(raw, bytes.Trim(b, " \t\r\n")) {
			t.Fatalf("skip returned %q", raw)
		}
		if bytes.HasPrefix(bytes.TrimLeft(b, " \t\r\n"), []byte(`"`)) {
			checkString(t, b)
		}
	})
}
