package schema

import (
	"bytes"
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

type kind uint8

const (
	kUnset kind = iota
	kBool
	kInt
	kUint
	kFloat
	kString
	kText  // UnmarshalText: a string
	kJSON  // UnmarshalJSON(From): any value
	kHook  // Schemer
	kAny   // empty interface
	kTime  // RFC 3339 string
	kBytes // base64 string
	kArray
	kSlice
	kMap
	kStruct
)

// node is one Go type (pointers removed) in the schema graph.
type node struct {
	t    reflect.Type
	kind kind
	elem edge // kArray, kSlice, kMap

	fields []member // kStruct
	extra  *edge    // kStruct: embedded map catching unknown members
	open   bool     // kStruct: embedded jsontext.Value catching them

	hook jsontext.Value // kHook

	// Set by graph.components and nameDefs.
	index, low int
	onStack    bool
	scc        int
	cyclic     bool
	def        string // $defs name, if referenced by $ref
}

// edge points at a node; ptr says a pointer was followed to reach it.
type edge struct {
	n   *node
	ptr bool
}

type member struct {
	name     string
	required bool
	desc     string
	enum     []jsontext.Token
	itemEnum []jsontext.Token // enum tag on a slice or array field
	str      bool             // `,string`: numbers travel as JSON strings
	edge     edge
}

type resolver struct {
	root  reflect.Type
	nodes map[reflect.Type]*node
	order []*node  // first-seen order, for stable $defs
	path  []string // Go field names to the current type, for errors
}

func (r *resolver) errorf(format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if len(r.path) == 0 {
		return fmt.Errorf("schema: %v: %s", r.root, msg)
	}
	return fmt.Errorf("schema: %v: field %s: %s", r.root, strings.Join(r.path, "."), msg)
}

// resolve returns the node for t, building it on first sight.
func (r *resolver) resolve(t reflect.Type) (edge, error) {
	t, ptr, err := r.deref(t)
	if err != nil {
		return edge{}, err
	}
	if n := r.nodes[t]; n != nil {
		return edge{n, ptr}, nil
	}
	n := &node{t: t}
	r.nodes[t] = n
	r.order = append(r.order, n)
	return edge{n, ptr}, r.build(n)
}

// deref strips pointers, failing on cycles made only of pointers.
func (r *resolver) deref(t reflect.Type) (reflect.Type, bool, error) {
	var seen []reflect.Type
	for t.Kind() == reflect.Pointer {
		if slices.Contains(seen, t) {
			return nil, false, r.errorf("pointer cycle through %v", t)
		}
		seen = append(seen, t)
		t = t.Elem()
	}
	return t, seen != nil, nil
}

// methods reports whether *t can unmarshal itself from JSON or from text.
func methods(t reflect.Type) (jsonish, textish bool) {
	p := reflect.PointerTo(t)
	jsonish = p.Implements(reflect.TypeFor[json.Unmarshaler]()) ||
		p.Implements(reflect.TypeFor[json.UnmarshalerFrom]())
	textish = p.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
	return jsonish, textish
}

func (r *resolver) build(n *node) error {
	t := n.t
	if t.Kind() == reflect.Interface {
		if t.NumMethod() > 0 {
			return r.errorf("cannot decode into non-empty interface %v", t)
		}
		n.kind = kAny
		return nil
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[Schemer]()) {
		v := reflect.New(t).Interface().(Schemer).JSONSchema()
		if v.Kind() != '{' || !v.IsValid() {
			return r.errorf("%v.JSONSchema returned %q, want a JSON object", t, v)
		}
		// The first node is the root, whose $defs are the document's.
		if len(r.order) > 1 {
			if ref := documentRef(v); ref != "" {
				return r.errorf("%v.JSONSchema has \"$ref\": %q, which resolves against the whole document and so only works in the root type's schema; inline it", t, ref)
			}
		}
		n.kind, n.hook = kHook, v.Clone()
		return nil
	}
	switch t {
	case reflect.TypeFor[time.Time]():
		n.kind = kTime
		return nil
	case reflect.TypeFor[time.Duration]():
		return r.errorf("time.Duration has no JSON representation in encoding/json/v2; use a Schemer type")
	}
	switch jsonish, textish := methods(t); {
	case jsonish:
		n.kind = kJSON
		return nil
	case textish:
		n.kind = kText
		return nil
	}
	switch t.Kind() {
	case reflect.Bool:
		n.kind = kBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n.kind = kInt
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		n.kind = kUint
	case reflect.Float32, reflect.Float64:
		n.kind = kFloat
	case reflect.String:
		n.kind = kString
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 && t.Elem().PkgPath() == "" {
			n.kind = kBytes
			return nil
		}
		n.kind = kSlice
		if t.Kind() == reflect.Array {
			n.kind = kArray
		}
		var err error
		n.elem, err = r.resolve(t.Elem())
		return err
	case reflect.Map:
		k := t.Key()
		jsonish, textish := methods(k)
		// v2 cannot decode a time.Duration, as a key either.
		if !jsonish && !textish && k.Kind() != reflect.String && !isNumber(k.Kind()) || k == reflect.TypeFor[time.Duration]() {
			return r.errorf("map key type %v cannot be a JSON object name", k)
		}
		n.kind = kMap
		var err error
		n.elem, err = r.resolve(t.Elem())
		return err
	case reflect.Struct:
		n.kind = kStruct
		return r.object(n)
	default:
		return r.errorf("unsupported type %v", t)
	}
	return nil
}

// documentRef is the first "$ref" in the valid schema v that points into
// the document holding it ("#..."), or "". Tokens are walked, so text that
// only mentions a ref, in a description or an enum, is not one.
func documentRef(v jsontext.Value) string {
	dec := jsontext.NewDecoder(bytes.NewReader(v))
	ref := false // the last token was the member name "$ref"
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return "" // the end of v, which is valid
		}
		if tok.Kind() != '"' {
			ref = false
			continue
		}
		s := tok.String()
		if ref && strings.HasPrefix(s, "#") {
			return s
		}
		// In an object, names and values alternate: an odd count of
		// them means a name was just read.
		kind, n := dec.StackIndex(dec.StackDepth())
		ref = s == "$ref" && kind == '{' && n%2 == 1
	}
}

func isNumber(k reflect.Kind) bool { return k >= reflect.Int && k <= reflect.Float64 }

// object resolves a struct's members after encoding/json/v2 has vetted
// its tags, so the hand-written parsing below only sees valid ones.
func (r *resolver) object(n *node) error {
	if err := json.Unmarshal([]byte("{}"), reflect.New(n.t).Interface()); err != nil {
		return r.errorf("%v", err)
	}
	fields, fallback, err := structFields(n.t)
	if err != nil {
		return r.errorf("%v", err)
	}
	if fallback != nil {
		if fallback.Kind() == reflect.Map {
			e, err := r.resolve(fallback.Elem())
			if err != nil {
				return err
			}
			n.extra = &e
		} else {
			n.open = true
		}
	}
	n.fields = make([]member, len(fields))
	for i, f := range fields {
		r.path = append(r.path, f.goName)
		m, err := r.member(f)
		r.path = r.path[:len(r.path)-1]
		if err != nil {
			return err
		}
		n.fields[i] = m
	}
	return nil
}

func (r *resolver) member(f field) (member, error) {
	m := member{name: f.name, required: f.required, desc: f.desc, str: f.str}
	var err error
	if m.edge, err = r.resolve(f.typ); err != nil {
		return m, err
	}
	target := m.edge.n
	if m.str {
		switch target.kind {
		case kInt, kUint, kFloat, kText, kJSON, kHook:
		default:
			return m, r.errorf("invalid use of `string` option on %v", f.typ)
		}
	}
	if f.enum == "" {
		return m, nil
	}
	if target.kind == kArray || target.kind == kSlice {
		if m.str {
			return m, r.errorf("invalid use of `string` option on %v", f.typ)
		}
		m.itemEnum, err = r.enum(target.elem.n, f.enum, false)
		return m, err
	}
	m.enum, err = r.enum(target, f.enum, m.str)
	return m, err
}

// enum parses tag values as the destination type would decode them.
func (r *resolver) enum(n *node, tag string, str bool) ([]jsontext.Token, error) {
	var out []jsontext.Token
	for v := range strings.SplitSeq(tag, ",") {
		v = strings.TrimSpace(v)
		var tok jsontext.Token
		var err error
		if (n.kind == kInt || n.kind == kUint || n.kind == kFloat) && !isJSONNumber(v) {
			return nil, r.errorf("enum value %q is not a JSON number", v)
		}
		switch n.kind {
		case kBool:
			var b bool
			b, err = strconv.ParseBool(v)
			tok = jsontext.Bool(b)
		case kInt:
			var i int64
			i, err = strconv.ParseInt(v, 10, n.t.Bits())
			tok = jsontext.Int(i)
		case kUint:
			var u uint64
			u, err = strconv.ParseUint(v, 10, n.t.Bits())
			tok = jsontext.Uint(u)
		case kFloat:
			var f float64
			f, err = strconv.ParseFloat(v, n.t.Bits())
			if err == nil && (math.IsInf(f, 0) || math.IsNaN(f)) {
				err = strconv.ErrRange
			}
			tok = jsontext.Float(f)
		case kTime:
			_, err = time.Parse(time.RFC3339, v)
			tok = jsontext.String(v)
		case kString, kText, kJSON, kHook, kAny:
			tok = jsontext.String(v)
		default:
			return nil, r.errorf("enum tag on %v", n.t)
		}
		if err != nil {
			return nil, r.errorf("enum value %q does not fit %v", v, n.t)
		}
		if str {
			tok = jsontext.String(v)
		}
		out = append(out, tok)
	}
	return out, nil
}

// isJSONNumber reports whether v is a JSON number, which strconv's grammar
// is looser than (+1, 00, 0x1p3).
func isJSONNumber(v string) bool {
	j := jsontext.Value(v)
	return j.IsValid() && j.Kind() == '0'
}
