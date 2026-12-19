package object

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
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
	props    map[string]*shape
	required []string
	closed   bool   // additionalProperties is false
	extra    *shape // additionalProperties is a schema
	items    *shape
	anyOf    []*shape
	allOf    []*shape
}

type rawShape struct {
	Ref        string                    `json:"$ref"`
	Type       jsontext.Value            `json:"type"`
	Properties map[string]jsontext.Value `json:"properties"`
	Required   []string                  `json:"required"`
	Items      jsontext.Value            `json:"items"`
	Additional jsontext.Value            `json:"additionalProperties"`
	AnyOf      []jsontext.Value          `json:"anyOf"`
	OneOf      []jsontext.Value          `json:"oneOf"`
	AllOf      []jsontext.Value          `json:"allOf"`
}

// shapeBuilder resolves local $refs into one shared node per target, so
// recursive schemas become cyclic shapes.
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
		return &shape{}, nil
	case "false":
		return &shape{never: true}, nil
	}
	if b.nodes++; b.nodes > maxShapeNodes {
		return nil, errors.New("schema too large")
	}
	var r rawShape
	if err := json.Unmarshal(sch, &r); err != nil {
		return nil, err
	}
	if r.Ref != "" {
		if s, ok := b.memo[r.Ref]; ok {
			return s, nil
		}
		target, err := b.lookup(r.Ref)
		if err != nil {
			return nil, err
		}
		s := &shape{}
		b.memo[r.Ref] = s
		t, err := b.build(target)
		if err != nil {
			return nil, err
		}
		*s = *t
		return s, nil
	}
	s := &shape{required: r.Required}
	for _, t := range schemaTypes(r.Type) {
		switch t {
		case "null":
			s.kinds |= kNull
			s.nullable = true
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
	if len(r.Properties) > 0 {
		s.props = make(map[string]*shape, len(r.Properties))
		for _, name := range slices.Sorted(maps.Keys(r.Properties)) {
			c, err := b.build(r.Properties[name])
			if err != nil {
				return nil, err
			}
			s.props[name] = c
		}
	}
	switch string(bytes.TrimSpace(r.Additional)) {
	case "", "true":
	case "false":
		s.closed = true
	default:
		c, err := b.build(r.Additional)
		if err != nil {
			return nil, err
		}
		s.extra = c
	}
	if len(bytes.TrimSpace(r.Items)) > 0 {
		c, err := b.build(r.Items)
		if err != nil {
			return nil, err
		}
		s.items = c
	}
	for _, list := range [...][]jsontext.Value{r.AnyOf, r.OneOf} {
		for _, alt := range list {
			c, err := b.build(alt)
			if err != nil {
				return nil, err
			}
			s.anyOf = append(s.anyOf, c)
		}
	}
	for _, alt := range r.AllOf {
		c, err := b.build(alt)
		if err != nil {
			return nil, err
		}
		s.allOf = append(s.allOf, c)
	}
	s.finish()
	return s, nil
}

// finish folds the combinators into kinds and nullable: a union over
// anyOf alternatives, and for allOf the alternatives' common kinds.
func (s *shape) finish() {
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
	}
	if len(s.allOf) > 0 && !s.nullable {
		s.nullable = true
		for _, a := range s.allOf {
			s.nullable = s.nullable && a.nullable
		}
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
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(cur, &obj); err != nil {
			return nil, fmt.Errorf("$ref %q: %w", ref, err)
		}
		next, ok := obj[part]
		if !ok {
			return nil, fmt.Errorf("$ref %q not found", ref)
		}
		cur = next
	}
	return cur, nil
}

func schemaTypes(raw jsontext.Value) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	return nil
}

// member returns the shape of member name, and false when the schema is
// closed and has no such member. A nil shape allows everything.
func (s *shape) member(name []byte) (*shape, bool) {
	if s == nil {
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
	if s == nil {
		return nil
	}
	return s.items
}

// validIntegral reports whether the JSON number tok has no fractional
// part, as JSON Schema's "integer" requires: 1 and 1.0 and 1e2 qualify.
func validIntegral(tok []byte) bool {
	if !bytes.ContainsAny(tok, ".eE") {
		return true
	}
	f, err := strconv.ParseFloat(string(tok), 64)
	return err == nil && f == float64(int64(f))
}
