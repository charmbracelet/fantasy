package object

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// kindSet is a set of JSON value kinds a schema allows. The empty set
// means the schema does not constrain the kind.
type kindSet uint8

const (
	kNull kindSet = 1 << iota
	kBool
	kString
	kNumber  // any number
	kInteger // a number with no fraction (JSON Schema "integer")
	kObject
	kArray
)

// kindOf returns the kind bit of the JSON value whose first byte is b, or
// 0 when b starts no value.
func kindOf(b byte) kindSet {
	switch {
	case b == '{':
		return kObject
	case b == '[':
		return kArray
	case b == '"':
		return kString
	case b == 't' || b == 'f':
		return kBool
	case b == 'n':
		return kNull
	case b == '-' || '0' <= b && b <= '9':
		return kNumber
	}
	return 0
}

func (k kindSet) String() string {
	var names []string
	for _, e := range [...]struct {
		bit  kindSet
		name string
	}{{kNull, "null"}, {kBool, "boolean"}, {kString, "string"}, {kNumber, "number"}, {kInteger, "integer"}, {kObject, "object"}, {kArray, "array"}} {
		if k&e.bit != 0 {
			names = append(names, e.name)
		}
	}
	return strings.Join(names, " or ")
}

// accepts reports whether a value of kind got (a single bit) is allowed.
func (k kindSet) accepts(got kindSet) bool {
	if k == 0 {
		return true
	}
	if got == kNumber {
		return k&(kNumber|kInteger) != 0
	}
	return k&got != 0
}

// shape is the part of a JSON Schema that streaming and validation use:
// kinds, members, required names, items, additionalProperties and the
// anyOf/oneOf/allOf combinators. Everything else (formats, bounds,
// enums, patterns) is left to the provider and to Call.Validate.
type shape struct {
	kinds    kindSet
	nullable bool // null is explicitly allowed; an unconstrained schema does not allow it
	never    bool // the schema is false: no value matches
	// nullType says the schema names null (type null, or an anyOf branch
	// that does), as a Go pointer's does. A required member of such a type
	// may be omitted: omitted and null both decode to nil. A schema that
	// merely does not constrain the type is not nullType.
	nullType bool
	props    map[string]*shape
	required []string
	closed   bool   // additionalProperties is false
	extra    *shape // additionalProperties is a schema
	items    *shape
	anyOf    []*shape
	allOf    []*shape
	// single is the one alternative of an anyOf that is not just null: the
	// shape of a nullable type, whose members and items stand for the
	// whole.
	single *shape
}

// shapeBuilder resolves local $refs into one shared node per target, so
// recursive schemas become cyclic shapes. It reads schemas with jsontext
// alone, so a program that never decodes into a Go type (GenerateValue)
// does not link encoding/json/v2's reflection.
type shapeBuilder struct {
	root  jsontext.Value
	memo  map[string]*shape
	nodes int
}

// maxShapeNodes bounds the work a hostile or runaway schema can cause.
const maxShapeNodes = 100000

func parseShape(schema jsontext.Value) (*shape, error) {
	root := bytes.TrimSpace(schema)
	if len(root) == 0 {
		return nil, errors.New("empty schema")
	}
	b := &shapeBuilder{root: root, memo: map[string]*shape{}}
	return b.build(root)
}

func (b *shapeBuilder) build(sch jsontext.Value) (*shape, error) {
	sch = bytes.TrimSpace(sch)
	switch string(sch) {
	case "true":
		return &shape{nullable: true}, nil
	case "false":
		return &shape{never: true}, nil
	}
	if b.nodes++; b.nodes > maxShapeNodes {
		return nil, errors.New("schema too large")
	}
	d := jsontext.NewDecoder(bytes.NewReader(sch))
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return nil, errors.New("a schema must be an object or a boolean")
	}
	s := &shape{}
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
	s.finish(enum, enumNull)
	return s, nil
}

// ref returns the shape ref points to, shared with every other use.
func (b *shapeBuilder) ref(ref string) (*shape, error) {
	if s, ok := b.memo[ref]; ok {
		return s, nil
	}
	target, err := b.lookup(ref)
	if err != nil {
		return nil, err
	}
	s := &shape{}
	b.memo[ref] = s // before building, so a cycle finds it
	t, err := b.build(target)
	if err != nil {
		return nil, err
	}
	*s = *t
	return s, nil
}

// readOne reads one schema value into *dst when it starts with one of
// kinds (an array-form items, for one, is ignored).
func (b *shapeBuilder) readOne(d *jsontext.Decoder, dst **shape, kinds ...jsontext.Kind) error {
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

func (b *shapeBuilder) readList(d *jsontext.Decoder, dst *[]*shape) error {
	if d.PeekKind() != '[' {
		return d.SkipValue()
	}
	d.ReadToken()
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

func (b *shapeBuilder) properties(d *jsontext.Decoder, s *shape) error {
	if d.PeekKind() != '{' {
		return d.SkipValue()
	}
	d.ReadToken()
	s.props = map[string]*shape{}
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
	d.ReadToken()
	var names []string
	for d.PeekKind() != ']' {
		t, err := d.ReadToken()
		if err != nil {
			return nil, err
		}
		if t.Kind() == '"' {
			names = append(names, t.String())
		} else if k := t.Kind(); k == '{' || k == '[' {
			return nil, errors.New("unexpected nesting in a list of names")
		}
	}
	_, err := d.ReadToken()
	return names, err
}

func enumHasNull(v jsontext.Value) bool {
	d := jsontext.NewDecoder(bytes.NewReader(v))
	d.ReadToken()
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
func (s *shape) setTypes(v jsontext.Value) {
	for _, t := range schemaTypes(v) {
		switch t {
		case "null":
			s.kinds |= kNull
			s.nullable, s.nullType = true, true
		case "boolean":
			s.kinds |= kBool
		case "string":
			s.kinds |= kString
		case "number":
			s.kinds |= kNumber
		case "integer":
			s.kinds |= kInteger
		case "object":
			s.kinds |= kObject
		case "array":
			s.kinds |= kArray
		}
	}
}

// finish folds the combinators into kinds and nullable: a union over
// anyOf alternatives, and allOf's alternatives must all allow what the
// schema itself does. A schema that names no type allows null, as JSON
// Schema does, unless its enum leaves null out.
func (s *shape) finish(enum, enumNull bool) {
	if len(s.anyOf) > 0 {
		var u kindSet
		nullable, constrained := false, true
		for _, a := range s.anyOf {
			if a.kinds == 0 {
				constrained = false
			}
			u |= a.kinds
			nullable = nullable || a.nullable
		}
		if s.kinds == 0 && constrained {
			s.kinds = u
		}
		s.nullable = s.nullable || nullable
		for _, a := range s.anyOf {
			s.nullType = s.nullType || a.nullType
			if a.kinds == kNull {
				continue
			}
			if s.single != nil {
				s.single = nil
				break
			}
			s.single = a
		}
	} else if s.kinds == 0 {
		s.nullable = !enum || enumNull
	}
	for _, a := range s.allOf {
		s.nullable = s.nullable && a.nullable
	}
}

func (b *shapeBuilder) lookup(ref string) (jsontext.Value, error) {
	if ref == "#" {
		return b.root, nil
	}
	path, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, fmt.Errorf("unsupported $ref %q", ref)
	}
	cur := b.root
	for part := range strings.SplitSeq(path, "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		next, ok := member(cur, part)
		if !ok {
			return nil, fmt.Errorf("$ref %q not found", ref)
		}
		cur = next
	}
	return cur, nil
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

// member returns the shape of member name, and false when the schema is
// closed and has no such member. A nil shape allows everything.
func (s *shape) member(name []byte) (*shape, bool) {
	if s = s.eff(); s == nil {
		return nil, true
	}
	if c, ok := s.props[string(name)]; ok {
		return c, true
	}
	if s.extra != nil {
		return s.extra, true
	}
	return nil, !s.closed
}

func (s *shape) elem() *shape {
	if s = s.eff(); s == nil {
		return nil
	}
	return s.items
}

// eff returns the shape whose members and items apply: a nullable type's
// own. The chain is bounded, in case a schema is its own alternative.
func (s *shape) eff() *shape {
	for range 8 {
		if s == nil || s.single == nil || s.props != nil || s.items != nil {
			break
		}
		s = s.single
	}
	return s
}

// validIntegral reports whether the valid JSON number tok has an integral
// value, in any notation: 1, 1.0, 10e-1 and 1e20 all do, 1.5 and 25e-1 do
// not. It reads the digits, so it is exact where a float would round.
func validIntegral(tok []byte) bool {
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
