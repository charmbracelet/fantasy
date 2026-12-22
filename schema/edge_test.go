package schema

import (
	"encoding/json/jsontext"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestPointerSliceEnum: an enum tag on a *[]T constrains its items.
func TestPointerSliceEnum(t *testing.T) {
	for _, tc := range []struct {
		t    reflect.Type
		want string
	}{
		{reflect.TypeFor[struct {
			U *[]string `json:"u" enum:"a,b" description:"d"`
		}](), `{"anyOf":[{"type":"array","items":{"type":"string","enum":["a","b"]}},{"type":"null"}],"description":"d"}`},
		{reflect.TypeFor[struct {
			U *[1]*int `json:"u" enum:"1,2"`
		}](), `{"anyOf":[{"type":"array","items":{"anyOf":[{"type":"integer","enum":[1,2]},{"type":"null"}]},"minItems":1,"maxItems":1},{"type":"null"}]}`},
	} {
		got, err := Generate(tc.t)
		if err != nil {
			t.Fatal(err)
		}
		want := `{"type":"object","properties":{"u":` + tc.want + `},"required":["u"],"additionalProperties":false}`
		if string(got) != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// TestDurationMapKey: v2 cannot decode a time.Duration as a key either.
func TestDurationMapKey(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[map[time.Duration]int](),
		reflect.TypeFor[struct{ M map[time.Duration]string }](),
	} {
		if got, err := Generate(typ); err == nil || !strings.Contains(err.Error(), "time.Duration") {
			t.Errorf("%v: %s, %v; want a time.Duration error", typ, got, err)
		}
	}
}

// TestOldEmbedOptions: ",inline" and ",unknown" are not what
// encoding/json/v2 calls them, and it silently ignores both.
func TestOldEmbedOptions(t *testing.T) {
	type extra struct {
		A string `json:"a"`
	}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[struct {
			E extra `json:",inline"`
		}](),
		reflect.TypeFor[struct {
			M map[string]any `json:",unknown"`
		}](),
		reflect.TypeFor[struct {
			M map[string]any `json:"m,omitzero,inline"`
		}](),
	} {
		if got, err := Generate(typ); err == nil || !strings.Contains(err.Error(), "`embed`") {
			t.Errorf("%v: %s, %v; want an error suggesting embed", typ, got, err)
		}
	}
}

// selfRef describes itself with a $ref into its own $defs.
type selfRef struct{}

const selfRefSchema = `{"type":"object","properties":{"a":{"$ref":"#/$defs/A"}},"$defs":{"A":{"type":"string"}}}`

func (selfRef) JSONSchema() jsontext.Value { return jsontext.Value(selfRefSchema) }

// ownDefs has $defs it never refers to: nothing dangles.
type ownDefs struct{}

const ownDefsSchema = `{"type":"object","properties":{"s":{"type":"string"}},"$defs":{}}`

func (ownDefs) JSONSchema() jsontext.Value { return jsontext.Value(ownDefsSchema) }

// TestNestedSchemerDefs: "#/$defs/A" resolves against the whole document,
// so a Schemer that is not the root cannot refer to its own $defs.
func TestNestedSchemerDefs(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[struct{ S selfRef }](),
		reflect.TypeFor[[]*selfRef](),
		reflect.TypeFor[map[string]selfRef](),
	} {
		if got, err := Generate(typ); err == nil || !strings.Contains(err.Error(), "$defs") {
			t.Errorf("%v: %s, %v; want a $defs error", typ, got, err)
		}
	}
	// At the root the refs resolve.
	for _, typ := range []reflect.Type{reflect.TypeFor[selfRef](), reflect.TypeFor[*selfRef]()} {
		if got, err := Generate(typ); err != nil || string(got) != selfRefSchema {
			t.Errorf("%v: %s, %v", typ, got, err)
		}
	}
	if _, err := Generate(reflect.TypeFor[struct{ S ownDefs }]()); err != nil {
		t.Errorf("unreferenced $defs: %v", err)
	}
}
