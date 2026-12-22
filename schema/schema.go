// Package schema generates JSON Schemas (draft 2020-12) from Go types.
//
// A schema describes what encoding/json/v2 accepts when unmarshaling into
// the type, so a model's tool input decodes cleanly:
//
//   - Struct fields use their `json` names, or the Go name when untagged;
//     `json:"-"` and unexported fields are skipped. Fields without
//     omitempty or omitzero are required. A pointer is written anyOf
//     [T, null] so a model may answer null, which decodes to nil; a
//     pointer field without omitzero stays required, as OpenAI's strict
//     mode wants. Struct tags are checked by encoding/json/v2 itself: any
//     tag it rejects (including every `format` option) is an error here.
//   - Embedded structs and `json:",embed"` fields are promoted with v2's
//     dominance rules. Structs are closed (additionalProperties false)
//     unless they embed a map or jsontext.Value that catches unknown
//     members.
//   - `description:"..."` sets a field's description. `enum:"a,b,c"` sets
//     its allowed values, each checked against the field's type (for
//     slices and arrays, the element's); types without a fixed JSON type
//     take string values.
//   - A type implementing [Schemer] supplies its own schema. Otherwise a
//     type with UnmarshalJSON or UnmarshalJSONFrom accepts any value ({}),
//     one with UnmarshalText takes a string, time.Time is an RFC 3339
//     date-time string and []byte a base64 string.
//   - Recursive named types are written under the root's $defs and
//     referenced as "#/$defs/Name", never "#" (a recursive root is also
//     written inline at the top), since some converters only resolve
//     direct children of root $defs. A pointer back into its own cycle is
//     nullable like any pointer, so every schema has a finite instance.
//
// Generate fails, and For panics, for types encoding/json/v2 cannot decode
// into: channels, funcs, complex numbers, unsafe pointers, non-empty
// interfaces, time.Duration, pointer-only type cycles, map keys that are
// neither strings, numbers nor unmarshalers (or are time.Duration),
// `,string` on anything but numbers and unmarshalers, the `inline` and
// `unknown` tag options on anything but an unnamed anonymous field (v2
// calls them `embed`), a nested [Schemer] with a "$ref" into the document
// ("#..."), and fields promoted through an embedded pointer to an
// unexported struct.
//
// Generation walks the type with reflect on every call; callers that need
// a schema more than once keep the result.
package schema

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"reflect"
)

// Schemer is implemented by types that describe their own JSON input,
// typically ones with a custom UnmarshalJSON. Generate calls JSONSchema
// once, on a pointer to a new zero value, and requires a JSON object.
// A field's description and enum tags replace the keys it returns. Its
// $defs are not merged into the root's, and a "$ref" starting with "#"
// resolves against the whole document, so only the root type may have one:
// Generate fails for a nested Schemer that does.
type Schemer interface {
	JSONSchema() jsontext.Value
}

// Generate returns the compact JSON Schema for values of type t.
func Generate(t reflect.Type) (jsontext.Value, error) {
	if t == nil {
		return nil, errors.New("schema: nil type")
	}
	r := resolver{root: t, nodes: map[reflect.Type]*node{}}
	root, err := r.resolve(t)
	if err != nil {
		return nil, err
	}
	var g graph
	g.components(root.n)
	defs := nameDefs(r.order)

	var buf bytes.Buffer
	e := emitter{enc: jsontext.NewEncoder(&buf)}
	e.document(root.n, defs)
	if e.err != nil {
		return nil, e.err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// For returns the schema for T and panics if Generate fails. An
// unsupported T is a programming error the first call reveals, which lets
// tool constructors such as agent.NewTool stay error-free.
func For[T any]() jsontext.Value { return must(Generate(reflect.TypeFor[T]())) }

func must(v jsontext.Value, err error) jsontext.Value {
	if err != nil {
		panic(err)
	}
	return v
}
