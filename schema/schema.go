// Package schema generates JSON Schemas (draft 2020-12) from Go types.
//
// The schema describes what encoding/json/v2 accepts when unmarshaling
// into the type, so a model's tool input decodes cleanly:
//
//   - Struct fields use their `json` names, or the Go field name when
//     untagged; `json:"-"` and unexported fields are skipped.
//   - Fields without omitempty or omitzero are required.
//   - Embedded structs (and `json:",embed"` fields) are promoted with
//     v2's dominance rules. A map or jsontext.Value embed becomes
//     additionalProperties; any other struct is closed
//     (additionalProperties false).
//   - `description:"..."` sets a field's description and `enum:"a,b,c"`
//     its allowed values (applied to the items of a slice field).
//   - Types with JSON methods (including jsontext.Value and
//     json.RawMessage) are {}; types with text methods are strings.
//   - Recursive named types are emitted once under $defs and referenced
//     with $ref; a reference to the root type is {"$ref":"#"}.
//
// Generation walks the type with reflect on every call; callers that
// need a schema more than once keep the result.
package schema

import (
	"bytes"
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Generate returns the compact JSON Schema for t. It fails for types
// encoding/json/v2 cannot unmarshal into (channels, funcs, complex
// numbers, time.Duration without a `format` option, bool map keys) and
// for malformed `json`, `enum` or `format` tags.
func Generate(t reflect.Type) (jsontext.Value, error) {
	if t == nil {
		return nil, fmt.Errorf("schema: nil type")
	}
	g := &gen{fields: map[reflect.Type]*structInfo{}}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	g.root = t

	// Pass one finds the named types that refer back to themselves.
	g.seen = map[reflect.Type]bool{}
	g.schema(t, opts{})
	if g.err != nil {
		return nil, g.err
	}
	g.nameDefs()

	// Pass two writes the schema, cutting those types with $ref.
	var buf bytes.Buffer
	g.enc = jsontext.NewEncoder(&buf)
	g.body(t, opts{})
	if g.err != nil {
		return nil, g.err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// For returns the schema for T and panics if Generate fails. An
// unsupported T is a programming error that the first call reveals, so
// tool constructors such as agent.NewTool can stay error-free.
func For[T any]() jsontext.Value { return must(Generate(reflect.TypeFor[T]())) }

func must(v jsontext.Value, err error) jsontext.Value {
	if err != nil {
		panic(err)
	}
	return v
}

// opts are the per-field settings that shape a field's schema.
type opts struct {
	desc   string
	enum   string
	format string
	str    bool // the `string` option: numbers travel as JSON strings
}

type gen struct {
	enc    *jsontext.Encoder // nil during the discovery pass
	err    error
	root   reflect.Type
	fields map[reflect.Type]*structInfo

	// Discovery state: DFS stack, finished types, and back-edge targets.
	stack []reflect.Type
	seen  map[reflect.Type]bool
	defs  []reflect.Type
	names []string

	path    []string // Go field names down to the current value, for errors
	defsOut bool
}

func (g *gen) fail(format string, args ...any) {
	if g.err != nil {
		return
	}
	err := fmt.Errorf(format, args...)
	if len(g.path) > 0 {
		err = fmt.Errorf("schema: %v field %s: %w", g.root, strings.Join(g.path, "."), err)
	} else {
		err = fmt.Errorf("schema: %v: %w", g.root, err)
	}
	g.err = err
}

func (g *gen) tok(t jsontext.Token) {
	if g.enc == nil || g.err != nil {
		return
	}
	if err := g.enc.WriteToken(t); err != nil {
		g.fail("%w", err)
	}
}

func (g *gen) kv(k, v string) { g.tok(jsontext.String(k)); g.tok(jsontext.String(v)) }

func (g *gen) open(typ string, o opts) {
	g.tok(jsontext.BeginObject)
	if typ != "" {
		g.kv("type", typ)
	}
	if o.desc != "" {
		g.kv("description", o.desc)
	}
}

// close ends an object, writing $defs first if it is the root.
func (g *gen) close() {
	if g.enc != nil && g.enc.StackDepth() == 1 && !g.defsOut {
		g.defsOut = true
		g.writeDefs()
	}
	g.tok(jsontext.EndObject)
}

func (g *gen) defIndex(t reflect.Type) int {
	for i, d := range g.defs {
		if d == t {
			return i
		}
	}
	return -1
}

// schema writes the schema of a value of type t, following pointers and
// replacing recursive named types with $ref.
func (g *gen) schema(t reflect.Type, o opts) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if g.err != nil {
		return
	}
	if t.Name() == "" {
		g.body(t, o)
		return
	}
	if g.enc == nil {
		for _, s := range g.stack {
			if s == t {
				if g.defIndex(t) < 0 {
					g.defs = append(g.defs, t)
				}
				return
			}
		}
		if g.seen[t] {
			return
		}
		g.stack = append(g.stack, t)
		g.body(t, o)
		g.stack = g.stack[:len(g.stack)-1]
		g.seen[t] = true
		return
	}
	i := g.defIndex(t)
	if i < 0 {
		g.body(t, o)
		return
	}
	if o.enum != "" {
		g.fail("enum tag on recursive type %v", t)
		return
	}
	g.tok(jsontext.BeginObject)
	if t == g.root {
		g.kv("$ref", "#")
	} else {
		g.kv("$ref", "#/$defs/"+g.names[i])
	}
	if o.desc != "" {
		g.kv("description", o.desc)
	}
	g.tok(jsontext.EndObject)
}

func (g *gen) writeDefs() {
	n := 0
	for _, d := range g.defs {
		if d != g.root {
			n++
		}
	}
	if n == 0 {
		return
	}
	g.tok(jsontext.String("$defs"))
	g.tok(jsontext.BeginObject)
	for i, d := range g.defs {
		if d == g.root {
			continue
		}
		g.tok(jsontext.String(g.names[i]))
		g.body(d, opts{})
	}
	g.tok(jsontext.EndObject)
}

// nameDefs gives each def its type name, made safe for a JSON pointer
// and unique.
func (g *gen) nameDefs() {
	for _, d := range g.defs {
		name := []byte(d.Name())
		for j, c := range name {
			if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '.' || c == '-') {
				name[j] = '_'
			}
		}
		base, s := string(name), string(name)
		for n := 2; contains(g.names, s); n++ {
			s = base + "_" + strconv.Itoa(n)
		}
		g.names = append(g.names, s)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// methods reports whether t (or *t) has JSON or text (un)marshal methods.
func methods(t reflect.Type) (jsonish, textish bool) {
	p := reflect.PointerTo(t)
	impl := func(i reflect.Type) bool { return t.Implements(i) || p.Implements(i) }
	jsonish = impl(reflect.TypeFor[json.Marshaler]()) || impl(reflect.TypeFor[json.MarshalerTo]()) ||
		impl(reflect.TypeFor[json.Unmarshaler]()) || impl(reflect.TypeFor[json.UnmarshalerFrom]())
	textish = impl(reflect.TypeFor[encoding.TextMarshaler]()) || impl(reflect.TypeFor[encoding.TextAppender]()) ||
		impl(reflect.TypeFor[encoding.TextUnmarshaler]())
	return jsonish, textish
}

// body writes the schema of t itself, never as a $ref.
func (g *gen) body(t reflect.Type, o opts) {
	switch t {
	case reflect.TypeFor[time.Time]():
		g.timeSchema(o)
		return
	case reflect.TypeFor[time.Duration]():
		g.durationSchema(o)
		return
	}
	k := t.Kind()
	if k != reflect.Interface {
		switch jsonish, textish := methods(t); {
		case jsonish:
			g.any(o)
			return
		case textish:
			g.leaf("string", o)
			return
		}
	}
	if o.str && !isNumber(k) {
		g.fail("invalid use of `string` option on %v", t)
		return
	}
	switch k {
	case reflect.Bool:
		g.leaf("boolean", o)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		g.leaf("integer", o)
	case reflect.Float32, reflect.Float64:
		g.leaf("number", o)
	case reflect.String:
		g.leaf("string", o)
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 && t.Elem().PkgPath() == "" {
			g.bytesSchema(t, o)
		} else {
			g.array(t, t.Elem(), o)
		}
	case reflect.Map:
		g.mapSchema(t, o)
	case reflect.Struct:
		g.object(t, o)
	case reflect.Interface:
		g.any(o)
	default:
		g.fail("unsupported type %v", t)
	}
}

func isNumber(k reflect.Kind) bool {
	return k >= reflect.Int && k <= reflect.Float64
}

// any accepts every value; an enum tag on it (say, a type with its own
// MarshalJSON) is taken as a list of strings.
func (g *gen) any(o opts) {
	g.open("", o)
	if o.enum != "" {
		g.enumValues("string", o.enum)
	}
	g.close()
}

// leaf writes a scalar schema; numbers become strings under `string`.
func (g *gen) leaf(typ string, o opts) {
	if o.str {
		typ = "string"
	}
	g.open(typ, o)
	if o.enum != "" {
		g.enumValues(typ, o.enum)
	}
	g.close()
}

func (g *gen) enumValues(typ, tag string) {
	g.tok(jsontext.String("enum"))
	g.tok(jsontext.BeginArray)
	for v := range strings.SplitSeq(tag, ",") {
		v = strings.TrimSpace(v)
		switch typ {
		case "string":
			g.tok(jsontext.String(v))
		case "boolean":
			b, err := strconv.ParseBool(v)
			if err != nil {
				g.fail("enum value %q is not a boolean", v)
			}
			g.tok(jsontext.Bool(b))
		case "integer":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				g.tok(jsontext.Int(n))
			} else if u, err := strconv.ParseUint(v, 10, 64); err == nil {
				g.tok(jsontext.Uint(u))
			} else {
				g.fail("enum value %q is not an integer", v)
			}
		case "number":
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f-f != 0 {
				g.fail("enum value %q is not a finite number", v)
			}
			g.tok(jsontext.Float(f))
		}
	}
	g.tok(jsontext.EndArray)
}

func (g *gen) timeSchema(o opts) {
	switch o.format {
	case "", "RFC3339", "RFC3339Nano":
		g.formatted("string", "date-time", o)
	case "DateOnly":
		g.formatted("string", "date", o)
	case "unix", "unixmilli", "unixmicro", "unixnano":
		g.leaf("number", opts{desc: o.desc, enum: o.enum})
	default:
		g.leaf("string", opts{desc: o.desc, enum: o.enum})
	}
}

func (g *gen) durationSchema(o opts) {
	switch o.format {
	case "":
		g.fail("time.Duration has no default JSON form; add a `format` option such as format:units or format:nano")
	case "units":
		g.leaf("string", opts{desc: o.desc, enum: o.enum})
	case "iso8601":
		g.formatted("string", "duration", o)
	case "sec", "milli", "micro":
		g.leaf("number", opts{desc: o.desc, enum: o.enum})
	case "nano":
		g.leaf("integer", opts{desc: o.desc, enum: o.enum})
	default:
		g.fail("unknown time.Duration format %q", o.format)
	}
}

func (g *gen) formatted(typ, format string, o opts) {
	g.open(typ, o)
	if o.enum != "" {
		g.enumValues(typ, o.enum)
	}
	g.kv("format", format)
	g.close()
}

func (g *gen) bytesSchema(t reflect.Type, o opts) {
	enc := o.format
	switch enc {
	case "array":
		g.array(t, t.Elem(), opts{desc: o.desc, enum: o.enum})
		return
	case "":
		enc = "base64"
	case "hex":
		enc = "base16"
	case "base64", "base64url", "base32", "base32hex", "base16":
	default:
		g.fail("unknown byte format %q", o.format)
		return
	}
	if o.enum != "" {
		g.fail("enum tag on bytes")
		return
	}
	g.open("string", o)
	g.kv("contentEncoding", enc)
	g.close()
}

func (g *gen) array(t, elem reflect.Type, o opts) {
	g.open("array", o)
	g.tok(jsontext.String("items"))
	g.schema(elem, opts{enum: o.enum})
	if t.Kind() == reflect.Array {
		g.tok(jsontext.String("minItems"))
		g.tok(jsontext.Int(int64(t.Len())))
		g.tok(jsontext.String("maxItems"))
		g.tok(jsontext.Int(int64(t.Len())))
	}
	g.close()
}

func (g *gen) mapSchema(t reflect.Type, o opts) {
	if o.enum != "" {
		g.fail("enum tag on map %v", t)
		return
	}
	key := t.Key()
	jsonish, textish := methods(key)
	if !jsonish && !textish && key.Kind() != reflect.String && !isNumber(key.Kind()) {
		g.fail("map key type %v cannot be a JSON object name", key)
		return
	}
	g.open("object", o)
	g.tok(jsontext.String("additionalProperties"))
	g.schema(t.Elem(), opts{})
	g.close()
}

func (g *gen) object(t reflect.Type, o opts) {
	if o.enum != "" {
		g.fail("enum tag on struct %v", t)
		return
	}
	info := g.fields[t]
	if info == nil {
		var err error
		if info, err = structFields(t); err != nil {
			g.fail("%w", err)
			return
		}
		g.fields[t] = info
	}
	g.open("object", o)
	g.tok(jsontext.String("properties"))
	g.tok(jsontext.BeginObject)
	for i := range info.fields {
		f := &info.fields[i]
		g.tok(jsontext.String(f.name))
		g.path = append(g.path, f.goName)
		g.schema(f.typ, f.opts)
		g.path = g.path[:len(g.path)-1]
	}
	g.tok(jsontext.EndObject)
	if info.required > 0 {
		g.tok(jsontext.String("required"))
		g.tok(jsontext.BeginArray)
		for i := range info.fields {
			if info.fields[i].required {
				g.tok(jsontext.String(info.fields[i].name))
			}
		}
		g.tok(jsontext.EndArray)
	}
	switch {
	case info.fallback == nil:
		g.tok(jsontext.String("additionalProperties"))
		g.tok(jsontext.False)
	case info.fallback.Kind() == reflect.Map:
		g.tok(jsontext.String("additionalProperties"))
		g.schema(info.fallback.Elem(), opts{})
	}
	g.close()
}
