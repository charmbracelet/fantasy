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

// LinkedA and LinkedB are mutually recursive.
type LinkedA struct {
	Next *LinkedB `json:"next,omitempty"`
}

type LinkedB struct {
	Back *LinkedA `json:"back,omitempty"`
}

type Selfie []Selfie

type Inner struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type inner struct {
	Hidden string `json:"hidden"`
}

type Outer struct {
	Inner
	*inner
	Name  string                    `json:"name"` // shallower than Inner.Name, wins
	Extra map[string]jsontext.Value `json:",embed"`
}

type Closed struct {
	Inner `json:"inner"` // explicit name: a regular field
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
	Dash     string  `json:"-,"`
	Quoted   string  `json:"'a,b'"`
	OmitE    string  `json:",omitempty"`
	OmitZ    int     `json:",omitzero"`
	Str      int64   `json:",string"`
	StrPtr   *int    `json:",string"`
	Desc     string  `json:"desc" description:"What it is"`
	Units    Unit    `json:"units" enum:"celsius, fahrenheit"`
	Level    int     `json:"level" enum:"1,2,3"`
	Ratio    float64 `json:"ratio" enum:"0.5,1"`
	Flag     bool    `json:"flag" enum:"true"`
	Many     []Unit  `json:"many" enum:"a,b" description:"list"`
	private  string
}

type Formats struct {
	When  time.Time     `json:"when"`
	Day   time.Time     `json:"day,format:DateOnly"`
	Epoch time.Time     `json:"epoch,format:unix"`
	Kit   time.Time     `json:"kit,format:Kitchen"`
	Dur   time.Duration `json:"dur,format:units"`
	ISO   time.Duration `json:"iso,format:iso8601"`
	Nano  time.Duration `json:"nano,format:nano"`
	Hex   []byte        `json:"hex,format:hex"`
	Arr   []byte        `json:"arr,format:array"`
	Fixed [4]byte       `json:"fixed"`
}

type Methods struct {
	Raw    json.RawMessage `json:"raw"`
	Value  jsontext.Value  `json:"value"`
	Addr   netip.Addr      `json:"addr"`
	Custom custom          `json:"custom"`
	Any    any             `json:"any"`
	Err    error           `json:"err"`
	Color  *custom         `json:"color,omitempty" enum:"red,green"`
}

type custom struct{ X int }

func (c *custom) UnmarshalJSON([]byte) error { return nil }

type namedByte uint8

func TestGenerate(t *testing.T) {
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
			`{"type":"object","properties":{"value":{"type":"integer"},"children":{"type":"array","items":{"$ref":"#"}}},"required":["value"],"additionalProperties":false}`,
		},
		{
			"recursive named slice",
			reflect.TypeFor[Selfie](),
			`{"type":"array","items":{"$ref":"#"}}`,
		},
		{
			"recursive defs",
			reflect.TypeFor[Tree](),
			`{"type":"object","properties":{` +
				`"root":{"$ref":"#/$defs/Node"},` +
				`"spare":{"$ref":"#/$defs/Node"},` +
				`"list":{"$ref":"#/$defs/LinkedA"}},` +
				`"required":["root","list"],"additionalProperties":false,"$defs":{` +
				`"Node":{"type":"object","properties":{"value":{"type":"integer"},"children":{"type":"array","items":{"$ref":"#/$defs/Node"}}},"required":["value"],"additionalProperties":false},` +
				`"LinkedA":{"type":"object","properties":{"next":{"type":"object","properties":{"back":{"$ref":"#/$defs/LinkedA"}},"additionalProperties":false}},"additionalProperties":false}}}`,
		},
		{
			"recursive under unnamed root",
			reflect.TypeFor[[]Node](),
			`{"type":"array","items":{"$ref":"#/$defs/Node"},"$defs":{"Node":{"type":"object","properties":{"value":{"type":"integer"},"children":{"type":"array","items":{"$ref":"#/$defs/Node"}}},"required":["value"],"additionalProperties":false}}}`,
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
				`"tail":{"type":"object","properties":{"street":{"type":"string"},"city":{"type":"string"}},"required":["street"],"additionalProperties":false}},` +
				`"required":["inner","tail"],"additionalProperties":false}`,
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
				`"a,b":{"type":"string"},` +
				`"OmitE":{"type":"string"},` +
				`"OmitZ":{"type":"integer"},` +
				`"Str":{"type":"string"},` +
				`"StrPtr":{"type":"string"},` +
				`"desc":{"type":"string","description":"What it is"},` +
				`"units":{"type":"string","enum":["celsius","fahrenheit"]},` +
				`"level":{"type":"integer","enum":[1,2,3]},` +
				`"ratio":{"type":"number","enum":[0.5,1]},` +
				`"flag":{"type":"boolean","enum":[true]},` +
				`"many":{"type":"array","description":"list","items":{"type":"string","enum":["a","b"]}}},` +
				`"required":["Untagged","renamed","-","a,b","Str","StrPtr","desc","units","level","ratio","flag","many"],"additionalProperties":false}`,
		},
		{
			"formats",
			reflect.TypeFor[Formats](),
			`{"type":"object","properties":{` +
				`"when":{"type":"string","format":"date-time"},` +
				`"day":{"type":"string","format":"date"},` +
				`"epoch":{"type":"number"},` +
				`"kit":{"type":"string"},` +
				`"dur":{"type":"string"},` +
				`"iso":{"type":"string","format":"duration"},` +
				`"nano":{"type":"integer"},` +
				`"hex":{"type":"string","contentEncoding":"base16"},` +
				`"arr":{"type":"array","items":{"type":"integer"}},` +
				`"fixed":{"type":"string","contentEncoding":"base64"}},` +
				`"required":["when","day","epoch","kit","dur","iso","nano","hex","arr","fixed"],"additionalProperties":false}`,
		},
		{
			"methods",
			reflect.TypeFor[Methods](),
			`{"type":"object","properties":{"raw":{},"value":{},"addr":{"type":"string"},"custom":{},"any":{},"err":{},"color":{"enum":["red","green"]}},` +
				`"required":["raw","value","addr","custom","any","err"],"additionalProperties":false}`,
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

func TestGenerateErrors(t *testing.T) {
	tests := []struct {
		name string
		typ  reflect.Type
		want string
	}{
		{"nil", nil, "nil type"},
		{"chan", reflect.TypeFor[chan int](), "unsupported type chan int"},
		{"func field", reflect.TypeFor[struct{ F func() }](), "F: unsupported type func()"},
		{"complex", reflect.TypeFor[complex128](), "unsupported type complex128"},
		{"bool keys", reflect.TypeFor[map[bool]int](), "map key type bool"},
		{"duration", reflect.TypeFor[struct{ D time.Duration }](), "add a `format` option"},
		{"string on bool", reflect.TypeFor[struct {
			B bool `json:",string"`
		}](), "invalid use of `string`"},
		{"bad int enum", reflect.TypeFor[struct {
			N int `enum:"1,two"`
		}](), `"two" is not an integer`},
		{"enum on struct", reflect.TypeFor[struct {
			A Address `enum:"x"`
		}](), "enum tag on struct"},
		{"bad byte format", reflect.TypeFor[struct {
			B []byte `json:",format:base99"`
		}](), `unknown byte format "base99"`},
		{"embedded non-struct", reflect.TypeFor[struct{ Unit }](), "needs a JSON name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Generate(tt.typ)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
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
	first := For[Big]()
	for range 50 {
		if got := For[Big](); !bytes.Equal(got, first) {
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

// TestRoundTrip checks that a value marshaled by json/v2 has exactly the
// members the schema lists, so the schema and the decoder agree.
func TestRoundTrip(t *testing.T) {
	var s struct {
		Properties map[string]jsontext.Value `json:"properties"`
	}
	if err := jsonv2.Unmarshal(For[Outer](), &s); err != nil {
		t.Fatal(err)
	}
	b, err := jsonv2.Marshal(Outer{inner: &inner{}})
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := jsonv2.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if len(v) != len(s.Properties) {
		t.Fatalf("marshaled %s, schema properties %v", b, s.Properties)
	}
	for k := range v {
		if _, ok := s.Properties[k]; !ok {
			t.Errorf("member %q missing from schema", k)
		}
	}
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
