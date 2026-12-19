package jsonr

import (
	"encoding/json/jsontext"
	"math/big"
	"strings"
	"testing"
	"unsafe"
)

func dec(s string) *jsontext.Decoder { return jsontext.NewDecoder(strings.NewReader(s)) }

func TestWalk(t *testing.T) {
	var s []byte
	var got []string
	var n int64
	var raw jsontext.Value
	var extra map[string]jsontext.Value
	names := []string{"hot"}
	d := dec(`{"a":"x\u0041","hot":"hot","n":7,"z":null,"r":[1, 2],"e":{"k":1},"nil":null}`)
	err := Object(d, &s, "t", func(name []byte) (err error) {
		switch string(name) {
		case "a", "z":
			var v string
			v, err = String(d, &s, "t")
			got = append(got, v)
		case "hot":
			var v string
			v, err = Name(d, &s, "t", names)
			if v == names[0] && unsafe.StringData(v) == unsafe.StringData(names[0]) {
				got = append(got, "const") // the element itself, not a copy
			}
		case "n":
			n, err = Int(d, "t")
		case "r":
			raw, err = Raw(d)
		default:
			err = Extra(d, &extra, name)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "xA,const," || n != 7 || string(raw) != "[1, 2]" || string(extra["e"]) != `{"k":1}` || string(extra["nil"]) != "null" {
		t.Fatalf("got %q n %d raw %s extra %v", got, n, raw, extra)
	}
}

// TestErrorsNameTheAPI: type errors carry the caller's prefix.
func TestErrorsNameTheAPI(t *testing.T) {
	var s []byte
	for name, f := range map[string]func() error{
		"string": func() error { _, err := Str(dec(`1`), &s, "messages"); return err },
		"int":    func() error { _, err := Int(dec(`"1"`), "messages"); return err },
		"object": func() error { return Object(dec(`[]`), &s, "messages", nil) },
	} {
		if err := f(); err == nil || !strings.HasPrefix(err.Error(), "messages: expected ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Object(dec(`null`), &s, "x", nil); err != nil {
		t.Errorf("null object: %v", err)
	}
}

func TestIntAcceptsIntegralFloats(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int64
		ok   bool
	}{
		{`7`, 7, true}, {`-7`, -7, true}, {`0`, 0, true}, {`-0`, 0, true}, {`null`, 0, true},
		{`10.0`, 10, true}, {`10.000`, 10, true}, {`-10.0`, -10, true},
		{`1e3`, 1000, true}, {`1E3`, 1000, true}, {`1e+3`, 1000, true}, {`1.5e3`, 1500, true},
		{`1.50e1`, 15, true}, {`100e-2`, 1, true}, {`12000e-3`, 12, true}, {`0.0`, 0, true}, {`0e999999999999`, 0, true},
		{`0.1e1`, 1, true}, {`-0.0`, 0, true},
		{`9223372036854775807`, 1<<63 - 1, true}, {`9223372036854775807.0`, 1<<63 - 1, true},
		{`-9223372036854775808`, -1 << 63, true}, {`-9.223372036854775808e18`, -1 << 63, true},
		{`9007199254740993.0`, 9007199254740993, true}, // above 2^53: a float64 would round it
		{`9.223372036854775807e18`, 1<<63 - 1, true},
		{`1.5`, 0, false}, {`10.5`, 0, false}, {`1e-1`, 0, false}, {`0.5`, 0, false}, {`-1.5e0`, 0, false},
		{`100e-3`, 0, false}, {`1.0000000000000000001`, 0, false},
		{`9223372036854775808`, 0, false}, {`9223372036854775808.0`, 0, false}, {`1e19`, 0, false},
		{`1e999999999999`, 0, false}, {`1e-999999999999`, 0, false}, {`-9223372036854775809`, 0, false},
		{`1e18`, 1e18, true}, {`9.3e18`, 0, false},
		{`"1"`, 0, false}, {`"10.0"`, 0, false}, {`true`, 0, false}, {`[]`, 0, false},
	} {
		got, err := Int(dec(c.in), "t")
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("Int(%s) = %d, %v; want %d ok=%v", c.in, got, err, c.want, c.ok)
		}
	}
}

// FuzzIntIntegral checks Int against exact big-number arithmetic.
func FuzzIntIntegral(f *testing.F) {
	for _, s := range []string{"10.0", "1e3", "1.5", "9223372036854775808", "-0.0e5", "123456789012345678e1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !jsontext.Value(s).IsValid() || jsontext.Value(s).Kind() != '0' {
			return
		}
		got, err := Int(dec(s), "t")
		r, ok := new(big.Rat).SetString(s)
		if !ok || len(s) > 64 {
			return // SetString refuses huge exponents
		}
		want := r.IsInt() && r.Num().IsInt64()
		if (err == nil) != want || (want && r.Num().Int64() != got) {
			t.Fatalf("Int(%s) = %d, %v; exact %v isInt=%v", s, got, err, r, r.IsInt())
		}
	})
}
