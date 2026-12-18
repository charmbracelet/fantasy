package jsonr

import (
	"encoding/json/jsontext"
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
