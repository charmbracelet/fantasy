package schema

import (
	"bytes"
	"encoding/json/jsontext"
	"strconv"
)

// graph finds strongly connected components (Tarjan) so recursion is
// known before anything is written.
type graph struct {
	next  int
	scc   int
	stack []*node
}

func (n *node) edges(yield func(e edge) bool) {
	if n.elem.n != nil && !yield(n.elem) {
		return
	}
	if n.extra != nil && !yield(*n.extra) {
		return
	}
	for i := range n.fields {
		if !yield(n.fields[i].edge) {
			return
		}
	}
}

func (g *graph) components(n *node) {
	g.next++
	n.index, n.low = g.next, g.next
	g.stack = append(g.stack, n)
	n.onStack = true
	self := false
	for e := range n.edges {
		switch m := e.n; {
		case m == n:
			self = true
		case m.index == 0:
			g.components(m)
			n.low = min(n.low, m.low)
		case m.onStack:
			n.low = min(n.low, m.index)
		}
	}
	if n.low != n.index {
		return
	}
	g.scc++
	top := len(g.stack) - 1
	for g.stack[top] != n {
		top--
	}
	members := g.stack[top:]
	for _, m := range members {
		m.onStack = false
		m.scc = g.scc
		m.cyclic = self || len(members) > 1
	}
	g.stack = g.stack[:top]
}

// nameDefs picks the named recursive types that become $defs and gives
// each a unique name safe in a JSON pointer. A recursive root goes there
// too instead of being "#": the AI SDK's Gemini conversion (behind the
// Vercel AI Gateway) only resolves direct children of root $defs.
func nameDefs(order []*node) []*node {
	var defs []*node
	used := map[string]bool{}
	for _, n := range order {
		if !n.cyclic || n.t.Name() == "" {
			continue
		}
		name := []byte(n.t.Name())
		for i, c := range name {
			if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '.' || c == '-') {
				name[i] = '_'
			}
		}
		s := string(name)
		for i := 2; used[s]; i++ {
			s = string(name) + "_" + strconv.Itoa(i)
		}
		used[s] = true
		n.def = s
		defs = append(defs, n)
	}
	return defs
}

type emitter struct {
	enc *jsontext.Encoder
	err error
}

func (e *emitter) tok(t jsontext.Token) {
	if e.err == nil {
		e.err = e.enc.WriteToken(t)
	}
}

func (e *emitter) val(v jsontext.Value) {
	if e.err == nil {
		e.err = e.enc.WriteValue(v)
	}
}

func (e *emitter) key(k string) { e.tok(jsontext.String(k)) }

func (e *emitter) kv(k, v string) { e.key(k); e.tok(jsontext.String(v)) }

// document writes the root schema with defs appended to it.
func (e *emitter) document(root *node, defs []*node) {
	e.body(root, nil, func() {
		if len(defs) == 0 {
			return
		}
		e.key("$defs")
		e.tok(jsontext.BeginObject)
		for _, d := range defs {
			e.key(d.def)
			e.body(d, nil, nil)
		}
		e.tok(jsontext.EndObject)
	})
}

// edge writes the schema for a reference from parent; m carries the
// field's annotations, if the reference is a struct field.
func (e *emitter) edge(parent *node, to edge, m *member, required bool) {
	nullable := required && to.ptr && to.n.cyclic && to.n.scc == parent.scc
	if !nullable {
		e.ref(to.n, m)
		return
	}
	e.tok(jsontext.BeginObject)
	e.key("anyOf")
	e.tok(jsontext.BeginArray)
	e.ref(to.n, &member{str: m != nil && m.str, enum: enumOf(m)})
	e.tok(jsontext.BeginObject)
	e.kv("type", "null")
	e.tok(jsontext.EndObject)
	e.tok(jsontext.EndArray)
	if m != nil && m.desc != "" {
		e.kv("description", m.desc)
	}
	e.tok(jsontext.EndObject)
}

func enumOf(m *member) []jsontext.Token {
	if m == nil {
		return nil
	}
	return m.enum
}

func (e *emitter) ref(n *node, m *member) {
	if n.def == "" {
		e.body(n, m, nil)
		return
	}
	e.tok(jsontext.BeginObject)
	e.kv("$ref", "#/$defs/"+n.def)
	e.annotate(m)
	e.tok(jsontext.EndObject)
}

func (e *emitter) annotate(m *member) {
	if m == nil {
		return
	}
	if m.desc != "" {
		e.kv("description", m.desc)
	}
	if m.enum != nil {
		e.key("enum")
		e.tok(jsontext.BeginArray)
		for _, t := range m.enum {
			e.tok(t)
		}
		e.tok(jsontext.EndArray)
	}
}

// body writes n's own schema; tail, if set, adds keys before the close.
func (e *emitter) body(n *node, m *member, tail func()) {
	if n.kind == kHook {
		e.hook(n.hook, m, tail)
		return
	}
	e.tok(jsontext.BeginObject)
	typ := ""
	switch n.kind {
	case kBool:
		typ = "boolean"
	case kInt, kUint:
		typ = "integer"
	case kFloat:
		typ = "number"
	case kString, kText, kTime, kBytes:
		typ = "string"
	case kArray, kSlice:
		typ = "array"
	case kMap, kStruct:
		typ = "object"
	}
	if m != nil && m.str && (n.kind == kInt || n.kind == kUint || n.kind == kFloat) {
		typ = "string"
	}
	if typ != "" {
		e.kv("type", typ)
	}
	e.annotate(m)
	switch n.kind {
	case kTime:
		e.kv("format", "date-time")
	case kBytes:
		e.kv("contentEncoding", "base64")
	case kArray, kSlice:
		var items *member
		if m != nil && m.itemEnum != nil {
			items = &member{enum: m.itemEnum}
		}
		e.key("items")
		e.edge(n, n.elem, items, n.kind == kArray)
		if n.kind == kArray {
			e.key("minItems")
			e.tok(jsontext.Int(int64(n.t.Len())))
			e.key("maxItems")
			e.tok(jsontext.Int(int64(n.t.Len())))
		}
	case kMap:
		e.key("additionalProperties")
		e.edge(n, n.elem, nil, false)
	case kStruct:
		e.object(n)
	}
	if tail != nil {
		tail()
	}
	e.tok(jsontext.EndObject)
}

func (e *emitter) object(n *node) {
	e.key("properties")
	e.tok(jsontext.BeginObject)
	required := 0
	for i := range n.fields {
		f := &n.fields[i]
		e.key(f.name)
		e.edge(n, f.edge, f, f.required)
		if f.required {
			required++
		}
	}
	e.tok(jsontext.EndObject)
	if required > 0 {
		e.key("required")
		e.tok(jsontext.BeginArray)
		for i := range n.fields {
			if n.fields[i].required {
				e.key(n.fields[i].name)
			}
		}
		e.tok(jsontext.EndArray)
	}
	switch {
	case n.extra != nil:
		e.key("additionalProperties")
		e.edge(n, *n.extra, nil, false)
	case !n.open:
		e.key("additionalProperties")
		e.tok(jsontext.False)
	}
}

// hook copies a Schemer's object, letting field tags override its
// description and enum.
func (e *emitter) hook(v jsontext.Value, m *member, tail func()) {
	dec := jsontext.NewDecoder(bytes.NewReader(v))
	if _, err := dec.ReadToken(); err != nil {
		e.err = err
		return
	}
	e.tok(jsontext.BeginObject)
	for dec.PeekKind() == '"' && e.err == nil {
		name, err := dec.ReadToken()
		if err != nil {
			e.err = err
			return
		}
		k := name.String()
		val, err := dec.ReadValue()
		if err != nil {
			e.err = err
			return
		}
		if m != nil && (k == "description" && m.desc != "" || k == "enum" && m.enum != nil) {
			continue
		}
		e.key(k)
		e.val(val)
	}
	e.annotate(m)
	if tail != nil {
		tail()
	}
	e.tok(jsontext.EndObject)
}
