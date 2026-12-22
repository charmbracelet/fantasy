// Package jsonshape reads and checks the part of a JSON Schema that can be
// enforced on JSON text without a Go type: kinds, members, required names,
// items, additionalProperties and the anyOf/oneOf/allOf combinators.
// Everything else (formats, bounds, enums, patterns) is left to the
// provider or the caller.
//
// It uses encoding/json/jsontext alone, never encoding/json/v2's
// reflection, so a program that validates JSON without decoding into a Go
// type does not link that machinery.
package jsonshape

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// KindSet is a set of JSON value kinds a schema allows. The empty set
// means the schema does not constrain the kind.
type KindSet uint8

// Kind is one JSON value kind: a KindSet with a single bit set.
type Kind = KindSet

// The JSON value kinds. Integer is a number with no fraction (JSON Schema
// "integer"); Number is any number.
const (
	KindNull KindSet = 1 << iota
	KindBool
	KindString
	KindNumber
	KindInteger
	KindObject
	KindArray
)

// KindOf returns the kind bit of the JSON value whose first byte is b, or
// 0 when b starts no value.
func KindOf(b byte) Kind {
	switch {
	case b == '{':
		return KindObject
	case b == '[':
		return KindArray
	case b == '"':
		return KindString
	case b == 't' || b == 'f':
		return KindBool
	case b == 'n':
		return KindNull
	case b == '-' || '0' <= b && b <= '9':
		return KindNumber
	}
	return 0
}

func (k KindSet) String() string {
	var names []string
	for _, e := range [...]struct {
		bit  KindSet
		name string
	}{{KindNull, "null"}, {KindBool, "boolean"}, {KindString, "string"}, {KindNumber, "number"}, {KindInteger, "integer"}, {KindObject, "object"}, {KindArray, "array"}} {
		if k&e.bit != 0 {
			names = append(names, e.name)
		}
	}
	return strings.Join(names, " or ")
}

// Accepts reports whether a value of kind got (a single bit) is allowed.
func (k KindSet) Accepts(got Kind) bool {
	if k == 0 {
		return true
	}
	if got == KindNumber {
		return k&(KindNumber|KindInteger) != 0
	}
	return k&got != 0
}

// Shape is the part of a JSON Schema that streaming and validation use:
// kinds, members, required names, items, additionalProperties and the
// anyOf/oneOf/allOf combinators. Recursive $refs become cycles through
// shared nodes, so a recursive schema is built once and checked over a
// finite value.
type Shape struct {
	// Kinds are the kinds a value may have; zero means unconstrained.
	Kinds KindSet
	// Nullable says null is explicitly allowed; an unconstrained schema
	// does not allow it.
	Nullable bool
	// Never says the schema is false: no value matches.
	Never bool
	// nullType says the schema names null (type null, or an anyOf branch
	// that does), as a Go pointer's does. A required member of such a type
	// may be omitted: omitted and null both decode to nil. A schema that
	// merely does not constrain the type is not nullType.
	nullType bool
	props    map[string]*Shape
	required []string
	closed   bool   // additionalProperties is false
	extra    *Shape // additionalProperties is a schema
	items    *Shape
	open     bool // patternProperties: names it matches are not listed
	tuple    bool // prefixItems: items does not cover every element
	anyOf    []*Shape
	allOf    []*Shape
	// single is the one alternative of an anyOf that is not just null: the
	// shape of a nullable type, whose members and items stand for the
	// whole.
	single *Shape
}

// builder resolves local $refs into one shared node per target, so
// recursive schemas become cyclic shapes.
type builder struct {
	root  jsontext.Value
	memo  map[string]*Shape
	defs  map[string]map[string]jsontext.Value
	nodes int
	depth int
	// combined are the schemas with combinators, in the order built.
	combined []combined
}

// combined is a schema with anyOf or allOf and what its own keywords say
// of null; settle derives the rest from the alternatives.
type combined struct {
	s                  *Shape
	nullable, nullType bool
	// typed says the schema's own type leaves null out, which no anyOf
	// alternative can widen.
	typed bool
}

// maxShapeNodes bounds the work a hostile or runaway schema can cause.
const maxShapeNodes = 100000

// maxShapeDepth bounds how deeply schemas nest: every level reads the
// whole of what is below it, so depth times size is the cost of parsing.
// A $ref starts over: its target is elsewhere in the document, and
// maxShapeNodes bounds how many can be chained.
const maxShapeDepth = 128

var errTooDeep = errors.New("schema is nested too deeply")

// tooDeep reports whether schema's JSON nests further than a schema of
// maxShapeDepth can (two containers a level, plus room for enum and
// default values). It stops there, so refusing such a schema costs
// little: reading it level by level would not.
func tooDeep(schema []byte) bool {
	d := jsontext.NewDecoder(bytes.NewBuffer(schema))
	for {
		if _, err := d.ReadToken(); err != nil {
			return false // the builder reports what is wrong
		}
		if d.StackDepth() > 2*maxShapeDepth+32 {
			return true
		}
	}
}

// Parse reads schema into a Shape. A $ref loop resolves to the shared
// node it starts from instead of being followed forever.
func Parse(schema jsontext.Value) (*Shape, error) {
	root := bytes.TrimSpace(schema)
	if len(root) == 0 {
		return nil, errors.New("empty schema")
	}
	if tooDeep(root) {
		return nil, errTooDeep
	}
	b := &builder{root: root, memo: map[string]*Shape{}}
	s, err := b.build(root)
	if err != nil {
		return nil, err
	}
	b.settle()
	return s, nil
}

func (b *builder) build(sch jsontext.Value) (*Shape, error) {
	if b.depth >= maxShapeDepth {
		return nil, errTooDeep
	}
	b.depth++
	defer func() { b.depth-- }()
	sch = bytes.TrimSpace(sch)
	switch string(sch) {
	case "true":
		return &Shape{Nullable: true}, nil
	case "false":
		return &Shape{Never: true}, nil
	}
	if b.nodes++; b.nodes > maxShapeNodes {
		return nil, errors.New("schema too large")
	}
	// A Buffer is decoded in place; another reader would be copied into
	// the decoder at every level.
	d := jsontext.NewDecoder(bytes.NewBuffer(sch))
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return nil, errors.New("a schema must be an object or a boolean")
	}
	s := &Shape{}
	var ref string
	enum, enumNull := false, false
	for d.PeekKind() != '}' {
		name, err := d.ReadToken()
		if err != nil {
			return nil, err
		}
		switch name.String() {
		case "$ref":
			t, err := d.ReadToken()
			if err != nil || t.Kind() != '"' {
				return nil, errors.New("$ref is not a string")
			}
			ref = t.String()
		case "type":
			v, err := d.ReadValue()
			if err != nil {
				return nil, err
			}
			s.setTypes(v)
		case "properties":
			err = b.properties(d, s)
		case "required":
			s.required, err = readNames(d)
		case "items":
			err = b.readOne(d, &s.items, '{', 't', 'f')
		case "patternProperties":
			s.open = true
			err = d.SkipValue()
		case "prefixItems":
			s.tuple = true
			err = d.SkipValue()
		case "additionalProperties":
			v, rerr := d.ReadValue()
			if rerr != nil {
				return nil, rerr
			}
			switch string(v) {
			case "false":
				s.closed = true
			case "true":
			default:
				if v.Kind() == '{' {
					s.extra, err = b.build(v)
				}
			}
		case "anyOf", "oneOf":
			err = b.readList(d, &s.anyOf)
		case "allOf":
			err = b.readList(d, &s.allOf)
		case "enum":
			var v jsontext.Value
			if v, err = d.ReadValue(); err == nil {
				enum, enumNull = true, enumHasNull(v)
			}
		default:
			err = d.SkipValue()
		}
		if err != nil {
			return nil, err
		}
	}
	if ref != "" {
		return b.ref(ref)
	}
	typed := s.Kinds != 0 && !s.Nullable // before finish folds anyOf in
	s.finish(enum, enumNull)
	if len(s.anyOf) > 0 || len(s.allOf) > 0 {
		b.combined = append(b.combined, combined{s, s.Nullable, s.nullType, typed})
		s.Nullable, s.nullType = false, false // until settle
	}
	return s, nil
}

// ref returns the shape ref points to, shared with every other use and
// with every $ref that only leads to it.
func (b *builder) ref(ref string) (*Shape, error) {
	if s, ok := b.memo[ref]; ok {
		return s, nil
	}
	// A target that is itself a $ref is followed here, never built: that
	// would copy a shape that may not be filled in yet.
	s := &Shape{}
	var names []string
	var target jsontext.Value
	for {
		var err error
		if target, err = b.lookup(ref); err != nil {
			return nil, err
		}
		b.memo[ref] = s // before building, so a cycle finds it
		names = append(names, ref)
		next, ok := refOf(target)
		if !ok {
			break
		}
		if t, ok := b.memo[next]; ok {
			if t == s {
				// A loop of $refs alone says nothing about the value.
				s.Nullable = true
				return s, nil
			}
			for _, n := range names {
				b.memo[n] = t
			}
			return t, nil
		}
		if b.nodes++; b.nodes > maxShapeNodes {
			return nil, errors.New("schema too large")
		}
		ref = next
	}
	depth := b.depth
	b.depth = 0
	t, err := b.build(target)
	b.depth = depth
	if err != nil {
		return nil, err
	}
	*s = *t
	if n := len(b.combined); n > 0 && b.combined[n-1].s == t {
		b.combined[n-1].s = s // settle the shared node, not the copy's source
	}
	return s, nil
}

// refOf returns the $ref of schema, beside which its other members say
// nothing.
func refOf(schema jsontext.Value) (string, bool) {
	v, ok := member(schema, "$ref")
	if !ok || v.Kind() != '"' {
		return "", false
	}
	name := schemaTypes(v) // the one string
	return name[0], name[0] != ""
}

// settle derives Nullable and nullType of every combinator schema: a union
// over anyOf alternatives, unless the schema's own type leaves null out,
// and every allOf alternative must allow null too. It waits until all
// $refs are filled in, and grows from what each schema says itself, so a
// $ref loop allows null only if something in it does.
func (b *builder) settle() {
	// Each pass only turns flags on, so stopping early rejects rather than
	// accepts; the bound keeps a hostile schema from costing a pass a node.
	for pass := range maxShapeDepth {
		changed := false
		for i := range b.combined {
			// Every other pass runs backwards: a $ref back to an outer
			// schema runs against the build order.
			c := b.combined[i]
			if pass&1 != 0 {
				c = b.combined[len(b.combined)-1-i]
			}
			null, nullType := c.nullable, c.nullType
			if len(c.s.anyOf) > 0 {
				hit, hitType := false, false
				for _, a := range c.s.anyOf {
					hit = hit || a.Nullable
					hitType = hitType || a.nullType
				}
				if !c.typed {
					null = null || hit
					nullType = nullType || hitType
				}
				null = null && hit
				nullType = nullType && hit
			}
			for _, a := range c.s.allOf {
				null = null && a.Nullable
			}
			if null != c.s.Nullable || nullType != c.s.nullType {
				c.s.Nullable, c.s.nullType, changed = null, nullType, true
			}
		}
		if !changed {
			return
		}
	}
}

// readOne reads one schema value into *dst when it starts with one of
// kinds (an array-form items, for one, is ignored).
func (b *builder) readOne(d *jsontext.Decoder, dst **Shape, kinds ...jsontext.Kind) error {
	v, err := d.ReadValue()
	if err != nil {
		return err
	}
	if !slices.Contains(kinds, v.Kind()) {
		return nil
	}
	*dst, err = b.build(v)
	return err
}

func (b *builder) readList(d *jsontext.Decoder, dst *[]*Shape) error {
	if d.PeekKind() != '[' {
		return d.SkipValue()
	}
	_, _ = d.ReadToken()
	for d.PeekKind() != ']' {
		v, err := d.ReadValue()
		if err != nil {
			return err
		}
		c, err := b.build(v)
		if err != nil {
			return err
		}
		*dst = append(*dst, c)
	}
	_, err := d.ReadToken()
	return err
}

func (b *builder) properties(d *jsontext.Decoder, s *Shape) error {
	if d.PeekKind() != '{' {
		return d.SkipValue()
	}
	_, _ = d.ReadToken()
	s.props = map[string]*Shape{}
	for d.PeekKind() != '}' {
		t, err := d.ReadToken()
		if err != nil {
			return err
		}
		name := t.String() // before the next read voids the token
		v, err := d.ReadValue()
		if err != nil {
			return err
		}
		if s.props[name], err = b.build(v); err != nil {
			return err
		}
	}
	_, err := d.ReadToken()
	return err
}

// readNames reads an array of strings, skipping anything else in it.
func readNames(d *jsontext.Decoder) ([]string, error) {
	if d.PeekKind() != '[' {
		return nil, d.SkipValue()
	}
	_, _ = d.ReadToken()
	var names []string
	seen := map[string]bool{} // a name listed twice is required once
	for d.PeekKind() != ']' {
		t, err := d.ReadToken()
		if err != nil {
			return nil, err
		}
		if t.Kind() == '"' {
			if n := t.String(); !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		} else if k := t.Kind(); k == '{' || k == '[' {
			return nil, errors.New("unexpected nesting in a list of names")
		}
	}
	_, err := d.ReadToken()
	return names, err
}

func enumHasNull(v jsontext.Value) bool {
	d := jsontext.NewDecoder(bytes.NewReader(v))
	_, _ = d.ReadToken()
	for d.PeekKind() != ']' && d.PeekKind() != 0 {
		if d.PeekKind() == 'n' {
			return true
		}
		if d.SkipValue() != nil {
			return false
		}
	}
	return false
}

// setTypes sets the kinds a "type" value names.
func (s *Shape) setTypes(v jsontext.Value) {
	for _, t := range schemaTypes(v) {
		switch t {
		case "null":
			s.Kinds |= KindNull
			s.Nullable, s.nullType = true, true
		case "boolean":
			s.Kinds |= KindBool
		case "string":
			s.Kinds |= KindString
		case "number":
			s.Kinds |= KindNumber
		case "integer":
			s.Kinds |= KindInteger
		case "object":
			s.Kinds |= KindObject
		case "array":
			s.Kinds |= KindArray
		}
	}
}

// finish folds anyOf into Kinds and single (settle does Nullable for the
// combinators). Without anyOf, a schema that names no type allows null, as
// JSON Schema does, unless its enum leaves null out.
func (s *Shape) finish(enum, enumNull bool) {
	if len(s.anyOf) > 0 {
		var u KindSet
		constrained := true
		for _, a := range s.anyOf {
			if a.Kinds == 0 {
				constrained = false
			}
			u |= a.Kinds
		}
		if s.Kinds == 0 && constrained {
			s.Kinds = u
		}
		for _, a := range s.anyOf {
			if a.Kinds == KindNull {
				continue
			}
			if s.single != nil {
				s.single = nil
				break
			}
			s.single = a
		}
	} else if s.Kinds == 0 {
		s.Nullable = !enum || enumNull
	}
}

func (b *builder) lookup(ref string) (jsontext.Value, error) {
	if ref == "#" {
		return b.root, nil
	}
	path, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, fmt.Errorf("unsupported $ref %q", ref)
	}
	if sec, key, ok := strings.Cut(path, "/"); ok && !strings.Contains(key, "/") && (sec == "$defs" || sec == "definitions") {
		key = unescapePointer(key)
		if v, ok := b.def(sec, key); ok {
			return v, nil
		}
		return nil, fmt.Errorf("$ref %q not found", ref)
	}
	cur := b.root
	for part := range strings.SplitSeq(path, "/") {
		part = unescapePointer(part)
		next, ok := member(cur, part)
		if !ok {
			return nil, fmt.Errorf("$ref %q not found", ref)
		}
		cur = next
	}
	return cur, nil
}

func unescapePointer(part string) string {
	return strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
}

func (b *builder) def(sec, key string) (jsontext.Value, bool) {
	if b.defs == nil {
		b.defs = map[string]map[string]jsontext.Value{}
	}
	m, ok := b.defs[sec]
	if !ok {
		m = map[string]jsontext.Value{}
		if raw, ok := member(b.root, sec); ok {
			d := jsontext.NewDecoder(bytes.NewReader(raw))
			if tok, err := d.ReadToken(); err == nil && tok.Kind() == '{' {
				for d.PeekKind() != '}' {
					t, err := d.ReadToken()
					if err != nil {
						break
					}
					k := t.String()
					val, err := d.ReadValue()
					if err != nil {
						break
					}
					m[k] = slices.Clone(val)
				}
			}
		}
		b.defs[sec] = m
	}
	v, ok := m[key]
	return v, ok
}

// member returns the value of the named member of the JSON object v.
func member(v jsontext.Value, name string) (jsontext.Value, bool) {
	d := jsontext.NewDecoder(bytes.NewReader(v))
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return nil, false
	}
	for d.PeekKind() != '}' {
		t, err := d.ReadToken()
		if err != nil {
			return nil, false
		}
		if t.String() != name {
			if d.SkipValue() != nil {
				return nil, false
			}
			continue
		}
		val, err := d.ReadValue()
		return slices.Clone(val), err == nil
	}
	return nil, false
}

// schemaTypes lists the names in a "type" value: one string or an array.
func schemaTypes(v jsontext.Value) []string {
	d := jsontext.NewDecoder(bytes.NewReader(bytes.TrimSpace(v)))
	var names []string
	depth := 0
	for {
		t, err := d.ReadToken()
		if err != nil {
			return names
		}
		switch t.Kind() {
		case '"':
			names = append(names, t.String())
		case '[':
			depth++
		case ']':
			depth--
		case '{':
			return nil
		}
		if depth == 0 {
			return names
		}
	}
}

// Member returns the shape of member name, and false when the schema is
// closed and has no such member. A nil shape allows everything.
func (s *Shape) Member(name []byte) (*Shape, bool) {
	if s = s.eff(); s == nil {
		return nil, true
	}
	if c, ok := s.props[string(name)]; ok {
		return c, true
	}
	if s.open {
		// The patterns are not evaluated, so neither closed nor the
		// schema for additional members can be applied.
		return nil, true
	}
	if s.extra != nil {
		return s.extra, true
	}
	return nil, !s.closed
}

// Elem returns the shape of an array element, nil when elements are
// unconstrained.
func (s *Shape) Elem() *Shape {
	if s = s.eff(); s == nil || s.tuple {
		return nil
	}
	return s.items
}

// eff returns the shape whose members and items apply: a nullable type's
// own. The chain is bounded, in case a schema is its own alternative.
func (s *Shape) eff() *Shape {
	for range 8 {
		if s == nil || s.single == nil || s.props != nil || s.items != nil || s.closed || s.extra != nil || s.open {
			break
		}
		s = s.single
	}
	return s
}

// ValidIntegral reports whether the valid JSON number tok has an integral
// value, in any notation: 1, 1.0, 10e-1 and 1e20 all do, 1.5 and 25e-1 do
// not. It reads the digits, so it is exact where a float would round.
func ValidIntegral(tok []byte) bool {
	tok = bytes.TrimPrefix(tok, []byte("-"))
	mant, exp, _ := bytes.Cut(bytes.ToLower(tok), []byte("e"))
	ip, frac, _ := bytes.Cut(mant, []byte("."))
	e := 0
	for _, c := range bytes.TrimPrefix(exp, []byte("+")) {
		if c == '-' {
			continue
		}
		if e < 1<<24 {
			e = e*10 + int(c-'0')
		}
	}
	if bytes.HasPrefix(exp, []byte("-")) {
		e = -e
	}
	digits := append(append([]byte{}, ip...), frac...)
	lead := len(digits) - len(bytes.TrimLeft(digits, "0"))
	digits = bytes.TrimRight(digits[lead:], "0")
	// Digit i of digits sits left of the decimal point when i < point.
	return len(digits) == 0 || len(digits) <= len(ip)-lead+e
}
