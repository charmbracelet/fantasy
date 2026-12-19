package schema

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"reflect"
	"slices"
	"testing"
	"time"
)

type v1Weather struct {
	Location string `json:"location" description:"City name"`
	Units    string `json:"units" enum:"celsius,fahrenheit,kelvin" description:"Temperature units"`
	Format   string `json:"format,omitempty" enum:"json,xml,text"`
}

type v1Person struct {
	Name      string          `json:"name"`
	Age       int             `json:"age"`
	Email     *string         `json:"email,omitempty"`
	Tags      []string        `json:"tags"`
	Address   Address         `json:"address"`
	Meta      map[string]int  `json:"meta,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Any       any             `json:"any"`
	When      time.Time       `json:"when"`
	FirstName string
}

type v1node struct {
	Type       string            `json:"type"`
	Properties map[string]v1node `json:"properties"`
	Required   []string          `json:"required"`
	Items      *v1node           `json:"items"`
	Ref        string            `json:"$ref"`
}

// TestV1Compat compares against schemas recorded from v1's
// schema.Generate + ToMap for the same structs. Every property v1 emitted
// must keep its name and type in v2 unless listed in diffs, which are
// intentional:
//   - payload: v1 said array of integers for json.RawMessage, which broke
//     tools taking raw JSON; v2 accepts any value ({}).
//   - any: v1 forced "object"; v2 accepts any value ({}).
//   - when: v1 described time.Time as an empty object; v2 is a date-time string.
//   - meta: v1 put the value schema under a literal "*" property; v2 uses
//     additionalProperties.
//   - FirstName: v1 snake-cased untagged names ("first_name"), which
//     json/v2 would never decode; v2 uses the Go name like json does.
//   - email: a pointer field. v1 left it optional but typed it plain; v2
//     also allows null, as anyOf [string, null], so a model may send null
//     for an optional pointer field.
//   - children: v1 cut recursion to {"type":"object"}; v2 uses $ref.
//
// v2 also adds additionalProperties:false to every struct (v1 left it
// open and the OpenAI provider patched it in for strict mode).
func TestV1Compat(t *testing.T) {
	tests := []struct {
		typ   reflect.Type
		v1    string
		diffs []string
	}{
		{
			reflect.TypeFor[v1Weather](),
			`{"properties":{"format":{"enum":["json","xml","text"],"type":"string"},"location":{"description":"City name","type":"string"},"units":{"description":"Temperature units","enum":["celsius","fahrenheit","kelvin"],"type":"string"}},"required":["location","units"],"type":"object"}`,
			nil,
		},
		{
			reflect.TypeFor[v1Person](),
			`{"properties":{"address":{"properties":{"city":{"type":"string"},"street":{"type":"string"}},"required":["street","city"],"type":"object"},"age":{"type":"integer"},"any":{"type":"object"},"email":{"type":"string"},"first_name":{"type":"string"},"meta":{"properties":{"*":{"type":"integer"}},"type":"object"},"name":{"type":"string"},"payload":{"items":{"type":"integer"},"type":"array"},"tags":{"items":{"type":"string"},"type":"array"},"when":{"properties":{},"type":"object"}},"required":["name","age","tags","address","any","when","first_name"],"type":"object"}`,
			[]string{"payload", "any", "when", "meta", "first_name", "email"},
		},
		{
			reflect.TypeFor[Node](),
			`{"properties":{"children":{"items":{"type":"object"},"type":"array"},"value":{"type":"integer"}},"required":["value"],"type":"object"}`,
			[]string{"children"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.typ.Name(), func(t *testing.T) {
			var v1, v2 v1node
			if err := jsonv2.Unmarshal([]byte(tt.v1), &v1); err != nil {
				t.Fatal(err)
			}
			got, err := Generate(tt.typ)
			if err != nil {
				t.Fatal(err)
			}
			if err := jsonv2.Unmarshal(got, &v2); err != nil {
				t.Fatal(err)
			}
			for name, p1 := range v1.Properties {
				if slices.Contains(tt.diffs, name) {
					continue
				}
				p2, ok := v2.Properties[name]
				if !ok {
					t.Errorf("v2 lost property %q", name)
					continue
				}
				if p1.Type != p2.Type {
					t.Errorf("%s: v1 type %q, v2 type %q", name, p1.Type, p2.Type)
				}
			}
			for _, r := range v1.Required {
				if !slices.Contains(tt.diffs, r) && !slices.Contains(v2.Required, r) {
					t.Errorf("v2 no longer requires %q", r)
				}
			}
		})
	}

	// The fixed fields, spelled out.
	var p struct {
		Properties map[string]jsontext.Value `json:"properties"`
	}
	if err := jsonv2.Unmarshal(For[v1Person](), &p); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"payload":   `{}`,
		"any":       `{}`,
		"when":      `{"type":"string","format":"date-time"}`,
		"meta":      `{"type":"object","additionalProperties":{"type":"integer"}}`,
		"FirstName": `{"type":"string"}`,
	} {
		if got := string(p.Properties[name]); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
}
