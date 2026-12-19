package schema

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2/schema/internal/other"
)

type Unit string

type Address struct {
	Street string `json:"street"`
	City   string `json:"city,omitempty"`
}

type Node struct {
	Value    int     `json:"value"`
	Children []*Node `json:"children,omitempty"`
}

type Tree struct {
	Root  Node    `json:"root"`
	Spare *Node   `json:"spare,omitzero"`
	List  LinkedA `json:"list"`
}

// LinkedA and LinkedB are mutually recursive through optional pointers.
type LinkedA struct {
	Next *LinkedB `json:"next,omitempty"`
}

type LinkedB struct {
	Back *LinkedA `json:"back,omitempty"`
}

// Chain's Next is required, so it must also accept null to terminate.
type Chain struct {
	ID   int    `json:"id"`
	Next *Chain `json:"next" description:"the rest"`
}

type Selfie []Selfie

type Graph map[string]Graph

type Box[T any] struct {
	Item T         `json:"item"`
	More []*Box[T] `json:"more"`
}

type Collide struct {
	A Node       `json:"a"`
	B other.Node `json:"b"`
	C Box[int]   `json:"c"`
}

type Inner struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type inner struct {
	Hidden string `json:"hidden"`
}

type Outer struct {
	Inner
	inner                           // unexported value embed: still promoted
	Name  string                    `json:"name"` // shallower than Inner.Name
	Extra map[string]jsontext.Value `json:",embed"`
}

type Closed struct {
	Inner `json:"inner"` // explicit name: a regular field
	inner `json:"in"`    // unexported, but named, so a regular field too
	Tail  struct {
		Address `json:",embed"`
	} `json:"tail"`
}

type Fallback struct {
	A    int            `json:"a"`
	Rest jsontext.Value `json:",embed"`
}

type Tags struct {
	Untagged string
	Renamed  string  `json:"renamed"`
	Skip     string  `json:"-"`
	Dash     string  `json:"-,omitempty"`
	OmitE    string  `json:",omitempty"`
	OmitZ    int     `json:",omitzero"`
	Str      int64   `json:",string"`
	StrPtr   *int    `json:",string,omitzero"`
	StrEnum  uint8   `json:"str_enum,string" enum:"1,2"`
	Desc     string  `json:"desc" description:"What it is"`
	Units    Unit    `json:"units" enum:"celsius, fahrenheit"`
	Level    int8    `json:"level" enum:"-1,2,3"`
	Ratio    float32 `json:"ratio" enum:"0.5,1"`
	Flag     bool    `json:"flag" enum:"true"`
	Many     []Unit  `json:"many" enum:"a,b" description:"list"`
	Case     string  `json:"case,case:ignore"`
	private  string
}

// Color has its own UnmarshalJSON and describes itself.
type Color struct{ r, g, b uint8 }

func (c *Color) UnmarshalJSON([]byte) error { return nil }

func (*Color) JSONSchema() jsontext.Value {
	return jsontext.Value(`{"type":"string","pattern":"^#[0-9a-f]{6}$","description":"hex color"}`)
}

// Level describes itself with a value receiver; the hook beats its kind.
type Level int

func (Level) JSONSchema() jsontext.Value {
	return jsontext.Value(`{"type":"string","enum":["low","high"]}`)
}

type Hooks struct {
	Color  Color  `json:"color"`
	Tagged Color  `json:"tagged" description:"brand color" enum:"#ffffff"`
	Level  *Level `json:"level,omitempty"`
}

type custom struct{ X int }

func (c *custom) UnmarshalJSON([]byte) error { return nil }

// textOnly marshals as text but cannot unmarshal from it.
type textOnly struct{ X int }

func (textOnly) MarshalText() ([]byte, error) { return nil, nil }

type Methods struct {
	Raw    json.RawMessage      `json:"raw"`
	Value  jsontext.Value       `json:"value"`
	Addr   netip.Addr           `json:"addr"`
	AddrS  netip.Addr           `json:"addr_s,string"`
	Custom custom               `json:"custom"`
	Text   textOnly             `json:"text"`
	Any    any                  `json:"any"`
	Enum   *custom              `json:"enum,omitempty" enum:"red,green"`
	Keys   map[netip.Addr]int   `json:"keys"`
	Floats map[float64]bool     `json:"floats"`
	Times  map[time.Time]string `json:"times"`
}

type namedByte uint8

type Loop *Loop

type LoopA *LoopB

type LoopB *LoopA

func TestGenerate(t *testing.T) {
	nodeDef := `{"type":"object","properties":{"value":{"type":"integer"},"children":{"type":"array","items":{"anyOf":[{"$ref":"#/$defs/Node"},{"type":"null"}]}}},"required":["value"],"additionalProperties":false}`
	tests := []struct {
		name string
		typ  reflect.Type
		want string
	}{
		{"bool", reflect.TypeFor[bool](), `{"type":"boolean"}`},
		{"int", reflect.TypeFor[int](), `{"type":"integer"}`},
		{"uint8", reflect.TypeFor[uint8](), `{"type":"integer"}`},
		{"float32", reflect.TypeFor[float32](), `{"type":"number"}`},
		{"string", reflect.TypeFor[string](), `{"type":"string"}`},
		{"named string", reflect.TypeFor[Unit](), `{"type":"string"}`},
		{"pointer", reflect.TypeFor[**int](), `{"type":"integer"}`},
		{"bytes", reflect.TypeFor[[]byte](), `{"type":"string","contentEncoding":"base64"}`},
		{"byte array", reflect.TypeFor[[4]byte](), `{"type":"string","contentEncoding":"base64"}`},
		{"named byte elems", reflect.TypeFor[[]namedByte](), `{"type":"array","items":{"type":"integer"}}`},
		{"time", reflect.TypeFor[time.Time](), `{"type":"string","format":"date-time"}`},
		{"slice", reflect.TypeFor[[]string](), `{"type":"array","items":{"type":"string"}}`},
		{"array", reflect.TypeFor[[3]int](), `{"type":"array","items":{"type":"integer"},"minItems":3,"maxItems":3}`},
		{"map", reflect.TypeFor[map[string][]bool](), `{"type":"object","additionalProperties":{"type":"array","items":{"type":"boolean"}}}`},
		{"int keys", reflect.TypeFor[map[int]string](), `{"type":"object","additionalProperties":{"type":"string"}}`},
		{"any", reflect.TypeFor[any](), `{}`},
		{"raw message", reflect.TypeFor[json.RawMessage](), `{}`},
		{"empty struct", reflect.TypeFor[struct{}](), `{"type":"object","properties":{},"additionalProperties":false}`},
		{
			"struct",
			reflect.TypeFor[Address](),
			`{"type":"object","properties":{"street":{"type":"string"},"city":{"type":"string"}},"required":["street"],"additionalProperties":false}`,
		},
		{
			"recursive root",
			reflect.TypeFor[*Node](),
			`{"type":"object","properties":{"value":{"type":"integer"},"children":{"type":"array","items":{"anyOf":[{"$ref":"#/$defs/Node"},{"type":"null"}]}}},"required":["value"],"additionalProperties":false,` +
				`"$defs":{"Node":` + nodeDef + `}}`,
		},
		{
			"required recursive pointer",
			reflect.TypeFor[Chain](),
			`{"type":"object","properties":{"id":{"type":"integer"},"next":{"anyOf":[{"$ref":"#/$defs/Chain"},{"type":"null"}],"description":"the rest"}},"required":["id","next"],"additionalProperties":false,` +
				`"$defs":{"Chain":{"type":"object","properties":{"id":{"type":"integer"},"next":{"anyOf":[{"$ref":"#/$defs/Chain"},{"type":"null"}],"description":"the rest"}},"required":["id","next"],"additionalProperties":false}}}`,
		},
		{
			"recursive named slice",
			reflect.TypeFor[Selfie](),
			`{"type":"array","items":{"$ref":"#/$defs/Selfie"},"$defs":{"Selfie":{"type":"array","items":{"$ref":"#/$defs/Selfie"}}}}`,
		},
		{
			"recursive map",
			reflect.TypeFor[struct {
				G Graph `json:"g"`
			}](),
			`{"type":"object","properties":{"g":{"$ref":"#/$defs/Graph"}},"required":["g"],"additionalProperties":false,` +
				`"$defs":{"Graph":{"type":"object","additionalProperties":{"$ref":"#/$defs/Graph"}}}}`,
		},
		{
			"recursive defs",
			reflect.TypeFor[Tree](),
			`{"type":"object","properties":{` +
				`"root":{"$ref":"#/$defs/Node"},` +
				`"spare":{"anyOf":[{"$ref":"#/$defs/Node"},{"type":"null"}]},` +
				`"list":{"$ref":"#/$defs/LinkedA"}},` +
				`"required":["root","list"],"additionalProperties":false,"$defs":{` +
				`"Node":` + nodeDef + `,` +
				`"LinkedA":{"type":"object","properties":{"next":{"anyOf":[{"$ref":"#/$defs/LinkedB"},{"type":"null"}]}},"additionalProperties":false},` +
				`"LinkedB":{"type":"object","properties":{"back":{"anyOf":[{"$ref":"#/$defs/LinkedA"},{"type":"null"}]}},"additionalProperties":false}}}`,
		},
		{
			"recursive under unnamed root",
			reflect.TypeFor[[]Node](),
			`{"type":"array","items":{"$ref":"#/$defs/Node"},"$defs":{"Node":` + nodeDef + `}}`,
		},
		{
			"def name collisions and generics",
			reflect.TypeFor[Collide](),
			`{"type":"object","properties":{"a":{"$ref":"#/$defs/Node"},"b":{"$ref":"#/$defs/Node_2"},"c":{"$ref":"#/$defs/Box_int_"}},"required":["a","b","c"],"additionalProperties":false,"$defs":{` +
				`"Node":` + nodeDef + `,` +
				`"Node_2":{"type":"object","properties":{"next":{"type":"array","items":{"$ref":"#/$defs/Node_2"}}},"required":["next"],"additionalProperties":false},` +
				`"Box_int_":{"type":"object","properties":{"item":{"type":"integer"},"more":{"type":"array","items":{"anyOf":[{"$ref":"#/$defs/Box_int_"},{"type":"null"}]}}},"required":["item","more"],"additionalProperties":false}}}`,
		},
		{
			"embedded",
			reflect.TypeFor[Outer](),
			`{"type":"object","properties":{"id":{"type":"string"},"hidden":{"type":"string"},"name":{"type":"string"}},"required":["id","hidden","name"],"additionalProperties":{}}`,
		},
		{
			"named embed and embed option",
			reflect.TypeFor[Closed](),
			`{"type":"object","properties":{` +
				`"inner":{"type":"object","properties":{"id":{"type":"string"},"name":{"type":"string"}},"required":["id","name"],"additionalProperties":false},` +
				`"in":{"type":"object","properties":{"hidden":{"type":"string"}},"required":["hidden"],"additionalProperties":false},` +
				`"tail":{"type":"object","properties":{"street":{"type":"string"},"city":{"type":"string"}},"required":["street"],"additionalProperties":false}},` +
				`"required":["inner","in","tail"],"additionalProperties":false}`,
		},
		{
			"jsontext embed",
			reflect.TypeFor[Fallback](),
			`{"type":"object","properties":{"a":{"type":"integer"}},"required":["a"]}`,
		},
		{
			"tags",
			reflect.TypeFor[Tags](),
			`{"type":"object","properties":{` +
				`"Untagged":{"type":"string"},` +
				`"renamed":{"type":"string"},` +
				`"-":{"type":"string"},` +
				`"OmitE":{"type":"string"},` +
				`"OmitZ":{"type":"integer"},` +
				`"Str":{"type":"string"},` +
				`"StrPtr":{"anyOf":[{"type":"string"},{"type":"null"}]},` +
				`"str_enum":{"type":"string","enum":["1","2"]},` +
				`"desc":{"type":"string","description":"What it is"},` +
				`"units":{"type":"string","enum":["celsius","fahrenheit"]},` +
				`"level":{"type":"integer","enum":[-1,2,3]},` +
				`"ratio":{"type":"number","enum":[0.5,1]},` +
				`"flag":{"type":"boolean","enum":[true]},` +
				`"many":{"type":"array","description":"list","items":{"type":"string","enum":["a","b"]}},` +
				`"case":{"type":"string"}},` +
				`"required":["Untagged","renamed","Str","str_enum","desc","units","level","ratio","flag","many","case"],"additionalProperties":false}`,
		},
		{
			"hooks",
			reflect.TypeFor[Hooks](),
			`{"type":"object","properties":{` +
				`"color":{"type":"string","pattern":"^#[0-9a-f]{6}$","description":"hex color"},` +
				`"tagged":{"type":"string","pattern":"^#[0-9a-f]{6}$","description":"brand color","enum":["#ffffff"]},` +
				`"level":{"anyOf":[{"type":"string","enum":["low","high"]},{"type":"null"}]}},` +
				`"required":["color","tagged"],"additionalProperties":false}`,
		},
		{
			"methods",
			reflect.TypeFor[Methods](),
			`{"type":"object","properties":{"raw":{},"value":{},"addr":{"type":"string"},"addr_s":{"type":"string"},"custom":{},` +
				`"text":{"type":"object","properties":{"X":{"type":"integer"}},"required":["X"],"additionalProperties":false},` +
				`"any":{},"enum":{"anyOf":[{"enum":["red","green"]},{"type":"null"}]},` +
				`"keys":{"type":"object","additionalProperties":{"type":"integer"}},` +
				`"floats":{"type":"object","additionalProperties":{"type":"boolean"}},` +
				`"times":{"type":"object","additionalProperties":{"type":"string"}}},` +
				`"required":["raw","value","addr","addr_s","custom","text","any","keys","floats","times"],"additionalProperties":false}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Generate(tt.typ)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
			if !got.IsValid() {
				t.Errorf("invalid JSON: %s", got)
			}
		})
	}
}

type badHook struct{}

func (badHook) JSONSchema() jsontext.Value { return jsontext.Value(`["not","an","object"]`) }

type hookCalls struct{}

var calls int // touched only by TestHookCalledOnce

func (*hookCalls) JSONSchema() jsontext.Value { calls++; return jsontext.Value(`{}`) }

type withMethods struct{ X int }

func (*withMethods) UnmarshalJSON([]byte) error { return nil }

type ptrEmbed struct {
	*inner
	X int `json:"x"`
}

type namedPtrEmbed struct {
	*inner `json:"in"`
}

type namedPtr *Address

// Go forbids embedding a named pointer, so the `embed` option is the only
// way to reach v2's rule against it.
type badEmbeds struct {
	P namedPtr `json:",embed"`
}

type twoFallbacks struct {
	A map[string]int `json:",embed"`
	B map[string]int `json:",embed"`
}

// A named field keeps withMethods' methods off methodEmbed itself.
type methodEmbed struct {
	W withMethods `json:",embed"`
}

type noExported struct{ a, b int }

func TestGenerateErrors(t *testing.T) {
	tests := []struct {
		name string
		typ  reflect.Type
		want string
	}{
		{"nil", nil, "nil type"},
		{"chan", reflect.TypeFor[chan int](), "unsupported type chan int"},
		{"func field", reflect.TypeFor[struct{ A struct{ F func() } }](), "field A.F: unsupported type func()"},
		{"complex", reflect.TypeFor[complex128](), "unsupported type complex128"},
		{"bool keys", reflect.TypeFor[map[bool]int](), "map key type bool"},
		{"error field", reflect.TypeFor[struct{ E error }](), "non-empty interface error"},
		{"duration", reflect.TypeFor[struct{ D time.Duration }](), "time.Duration"},
		{"pointer cycle root", reflect.TypeFor[Loop](), "pointer cycle"},
		{"pointer cycle nested", reflect.TypeFor[struct{ L []LoopA }](), "field L: pointer cycle"},
		{"bad hook", reflect.TypeFor[badHook](), "want a JSON object"},
		{"format tag", reflect.TypeFor[struct {
			T time.Time `json:",format:DateOnly"`
		}](), "unsupported `format` tag option"},
		{"trailing comma", reflect.TypeFor[struct {
			A string `json:"a,"`
		}](), "invalid trailing ','"},
		{"quoted name", reflect.TypeFor[struct {
			A string `json:"'a,b'"`
		}](), "malformed `json` tag"},
		{"duplicate option", reflect.TypeFor[struct {
			A int `json:",omitempty,omitempty"`
		}](), "duplicate appearance"},
		{"bad case", reflect.TypeFor[struct {
			A int `json:",case:loud"`
		}](), "unknown `case:loud`"},
		{"misspelled option", reflect.TypeFor[struct {
			A int `json:",omitEmpty"`
		}](), "specify `omitempty` instead"},
		// Built with StructOf so go vet's structtag check allows them.
		{"duplicate names", reflect.StructOf([]reflect.StructField{
			{Name: "A", Type: reflect.TypeFor[int](), Tag: `json:"x"`},
			{Name: "B", Type: reflect.TypeFor[int](), Tag: `json:"x"`},
		}), `conflict over JSON object name "x"`},
		{"two fallbacks", reflect.TypeFor[twoFallbacks](), "cannot both be a Go map"},
		{"named embed options", reflect.TypeFor[struct {
			Address `json:",embed,omitempty"`
		}](), "cannot have any options other than `embed`"},
		{"embedded methods", reflect.TypeFor[methodEmbed](), "must not implement marshal or unmarshal methods"},
		{"named pointer embed", reflect.TypeFor[badEmbeds](), "must be a Go struct"},
		{"tagged unexported", reflect.StructOf([]reflect.StructField{
			{Name: "a", PkgPath: "schema", Type: reflect.TypeFor[int](), Tag: `json:"a"`},
		}), "unexported Go struct field a"},
		{"no exported fields", reflect.TypeFor[noExported](), "no exported fields"},
		{"unexported pointer embed", reflect.TypeFor[ptrEmbed](), "promoted through embedded pointer inner"},
		{"named unexported pointer embed", reflect.TypeFor[namedPtrEmbed](), "pointer to an unexported struct"},
		{"string on bool", reflect.TypeFor[struct {
			B bool `json:",string"`
		}](), "invalid use of `string`"},
		{"string on time", reflect.TypeFor[struct {
			T time.Time `json:",string"`
		}](), "invalid use of `string`"},
		{"string on slice", reflect.TypeFor[struct {
			L []int `json:",string" enum:"1"`
		}](), "invalid use of `string`"},
		{"enum not int", reflect.TypeFor[struct {
			N int `enum:"1,two"`
		}](), `enum value "two" is not a JSON number`},
		{"enum plus sign", reflect.TypeFor[struct {
			N int `json:",string" enum:"+1"`
		}](), `enum value "+1" is not a JSON number`},
		{"enum leading zero", reflect.TypeFor[struct {
			N int `json:",string" enum:"00"`
		}](), `enum value "00" is not a JSON number`},
		{"enum hex float", reflect.TypeFor[struct {
			F float64 `enum:"0x1p3"`
		}](), `enum value "0x1p3" is not a JSON number`},
		{"enum overflow", reflect.TypeFor[struct {
			N int8 `enum:"127,128"`
		}](), `enum value "128" does not fit int8`},
		{"enum negative uint", reflect.TypeFor[struct {
			N uint `enum:"-1"`
		}](), `enum value "-1" does not fit uint`},
		{"enum float32 overflow", reflect.TypeFor[struct {
			F float32 `enum:"1e39"`
		}](), `does not fit float32`},
		{"enum string uint8", reflect.TypeFor[struct {
			N uint8 `json:",string" enum:"256"`
		}](), `enum value "256" does not fit uint8`},
		{"enum time", reflect.TypeFor[struct {
			T time.Time `enum:"yesterday"`
		}](), `does not fit time.Time`},
		{"enum on struct", reflect.TypeFor[struct {
			A Address `enum:"x"`
		}](), "enum tag on schema.Address"},
		{"embedded non-struct", reflect.TypeFor[struct{ Unit }](), "must be explicitly given a JSON name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Generate(tt.typ)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v (schema %s), want it to contain %q", err, got, tt.want)
			}
		})
	}
}

func TestHookCalledOnce(t *testing.T) {
	calls = 0
	For[struct {
		A hookCalls   `json:"a"`
		B []hookCalls `json:"b"`
		C *hookCalls  `json:"c"`
	}]()
	if calls != 1 {
		t.Fatalf("JSONSchema called %d times, want 1", calls)
	}
}

func TestForPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("For[chan int] did not panic")
		}
	}()
	For[chan int]()
}

func TestForMatchesGenerate(t *testing.T) {
	want, err := Generate(reflect.TypeFor[Tree]())
	if err != nil {
		t.Fatal(err)
	}
	if got := For[Tree](); !bytes.Equal(got, want) {
		t.Fatalf("For = %s, Generate = %s", got, want)
	}
}

// TestDeterministic guards against map iteration leaking into output.
func TestDeterministic(t *testing.T) {
	first := For[Collide]()
	for range 50 {
		if got := For[Collide](); !bytes.Equal(got, first) {
			t.Fatalf("output changed:\n%s\n%s", first, got)
		}
	}
}

func TestPropertyOrder(t *testing.T) {
	var s struct {
		Properties jsontext.Value `json:"properties"`
	}
	if err := jsonv2.Unmarshal(For[Big](), &s); err != nil {
		t.Fatal(err)
	}
	dec := jsontext.NewDecoder(bytes.NewReader(s.Properties))
	if _, err := dec.ReadToken(); err != nil {
		t.Fatal(err)
	}
	var names []string
	for dec.PeekKind() == '"' {
		tok, err := dec.ReadToken()
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tok.String())
		if err := dec.SkipValue(); err != nil {
			t.Fatal(err)
		}
	}
	want := reflect.VisibleFields(reflect.TypeFor[Big]())
	if len(names) != len(want) {
		t.Fatalf("got %d properties %v, want %d", len(names), names, len(want))
	}
	for i, f := range want {
		if names[i] != strings.ToLower(f.Name) {
			t.Fatalf("property %d = %q, want %q", i, names[i], strings.ToLower(f.Name))
		}
	}
}

// TestDecodeInstances builds the smallest instance each schema allows
// (every required property, nothing else) and decodes it into the Go
// type with encoding/json/v2, unknown members rejected, so schema and
// decoder agree on names, shapes and constructibility.
func TestDecodeInstances(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[Address](),
		reflect.TypeFor[Node](),
		reflect.TypeFor[Tree](),
		reflect.TypeFor[Chain](),
		reflect.TypeFor[Outer](),
		reflect.TypeFor[Closed](),
		reflect.TypeFor[Tags](),
		reflect.TypeFor[Hooks](),
		reflect.TypeFor[Collide](),
		reflect.TypeFor[Big](),
		reflect.TypeFor[v1Person](),
	} {
		t.Run(typ.Name(), func(t *testing.T) {
			var s map[string]any
			if err := jsonv2.Unmarshal(must(Generate(typ)), &s); err != nil {
				t.Fatal(err)
			}
			defs, _ := s["$defs"].(map[string]any)
			inst := instance(t, s, defs, 0)
			b, err := jsonv2.Marshal(inst, jsonv2.Deterministic(true))
			if err != nil {
				t.Fatal(err)
			}
			if err := jsonv2.Unmarshal(b, reflect.New(typ).Interface(), jsonv2.RejectUnknownMembers(true)); err != nil {
				t.Fatalf("decoding %s: %v", b, err)
			}
		})
	}
}

// instance returns a minimal value valid under s.
func instance(t *testing.T, s, defs map[string]any, depth int) any {
	t.Helper()
	if depth > 20 {
		t.Fatal("schema has no finite instance")
	}
	if ref, ok := s["$ref"].(string); ok {
		def, ok := defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
		if !ok {
			t.Fatalf("dangling $ref %q", ref)
		}
		return instance(t, def, defs, depth+1)
	}
	if alts, ok := s["anyOf"].([]any); ok {
		return instance(t, alts[len(alts)-1].(map[string]any), defs, depth+1)
	}
	if enum, ok := s["enum"].([]any); ok {
		return enum[0]
	}
	switch s["type"] {
	case "null":
		return nil
	case "boolean":
		return true
	case "integer", "number":
		return 1
	case "string":
		switch {
		case s["format"] == "date-time":
			return "2026-01-02T03:04:05Z"
		case s["contentEncoding"] == "base64":
			return "AAAAAA=="
		case s["pattern"] != nil:
			return "#000000"
		}
		return "1" // also decodes into numbers tagged `,string`
	case "array":
		n, _ := s["minItems"].(float64)
		out := make([]any, int(n))
		for i := range out {
			out[i] = instance(t, s["items"].(map[string]any), defs, depth+1)
		}
		return out
	case "object":
		out := map[string]any{}
		props, _ := s["properties"].(map[string]any)
		req, _ := s["required"].([]any)
		for _, r := range req {
			out[r.(string)] = instance(t, props[r.(string)].(map[string]any), defs, depth+1)
		}
		return out
	}
	return map[string]any{}
}

// Big has 20 fields covering the common kinds, for order and benchmarks.
type Big struct {
	F01 string            `json:"f01" description:"first"`
	F02 int               `json:"f02"`
	F03 int64             `json:"f03,omitempty"`
	F04 float64           `json:"f04"`
	F05 bool              `json:"f05"`
	F06 []string          `json:"f06"`
	F07 map[string]int    `json:"f07"`
	F08 *string           `json:"f08,omitzero"`
	F09 time.Time         `json:"f09"`
	F10 []byte            `json:"f10"`
	F11 Address           `json:"f11"`
	F12 []Address         `json:"f12"`
	F13 Unit              `json:"f13" enum:"a,b,c"`
	F14 json.RawMessage   `json:"f14"`
	F15 any               `json:"f15"`
	F16 [2]float32        `json:"f16"`
	F17 uint32            `json:"f17"`
	F18 map[string]Node   `json:"f18"`
	F19 *Address          `json:"f19,omitempty"`
	F20 map[string]string `json:"f20" description:"labels"`
}

func BenchmarkGenerate(b *testing.B) {
	typ := reflect.TypeFor[Big]()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Generate(typ); err != nil {
			b.Fatal(err)
		}
	}
}

// A pointer is anyOf [T, null] wherever it is, and a pointer field stays
// required unless tagged omitzero.
func TestPointersAreNullable(t *testing.T) {
	type in struct {
		N    *int            `json:"n"`
		O    *int            `json:"o,omitzero"`
		List []*string       `json:"list"`
		Map  map[string]*int `json:"map"`
	}
	const want = `{"type":"object","properties":{` +
		`"n":{"anyOf":[{"type":"integer"},{"type":"null"}]},` +
		`"o":{"anyOf":[{"type":"integer"},{"type":"null"}]},` +
		`"list":{"type":"array","items":{"anyOf":[{"type":"string"},{"type":"null"}]}},` +
		`"map":{"type":"object","additionalProperties":{"anyOf":[{"type":"integer"},{"type":"null"}]}}},` +
		`"required":["n","list","map"],"additionalProperties":false}`
	if got := string(For[in]()); got != want {
		t.Errorf("schema = %s\nwant     %s", got, want)
	}
}
