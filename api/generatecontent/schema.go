package generatecontent

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
	"strings"

	"charm.land/fantasy/v2/internal/jsonw"
)

// Gemini accepts JSON Schema in parametersJsonSchema and
// responseJsonSchema, $defs, $ref and additionalProperties included, but
// rejects a $ref cycle through required properties ("ref loops are only
// supported if they include optional or nullable property values"), even
// when the property also allows null, which is how package schema
// writes a required self-pointer. sanitize makes exactly those properties
// optional (nullable references whose target leads back to the schema
// holding them): a nil pointer is omitted instead of sent as null, and the
// Go decoder treats both the same.
func sanitize(s jsontext.Value) jsontext.Value {
	if !bytes.Contains(s, []byte(`"$ref"`)) || !bytes.Contains(s, []byte(`"null"`)) {
		return s // the common case costs two scans
	}
	d := jsontext.NewDecoder(bytes.NewReader(s))
	n, err := parseNode(d)
	if err == nil {
		// Only whitespace may follow the schema: ReadToken returns io.EOF
		// there, nil error for a second value and an error for garbage.
		if _, err = d.ReadToken(); err == nil {
			err = io.ErrUnexpectedEOF
		} else if err == io.EOF {
			err = nil
		}
	}
	if err != nil {
		return s // invalid schemas go out as given; the API reports them
	}
	if !n.relax() {
		return s
	}
	var e jsonw.Enc
	n.write(&e)
	if e.Err != nil {
		return s
	}
	return e.B
}

// node is a parsed JSON value: objects and arrays keep their children,
// everything else its raw bytes.
type node struct {
	kind  jsontext.Kind
	raw   jsontext.Value
	keys  []string
	elems []*node
}

func parseNode(d *jsontext.Decoder) (*node, error) {
	switch k := d.PeekKind(); k {
	case '{', '[':
		if _, err := d.ReadToken(); err != nil {
			return nil, err
		}
		n := &node{kind: k}
		end := jsontext.Kind('}')
		if k == '[' {
			end = ']'
		}
		for d.PeekKind() != end {
			if k == '{' {
				t, err := d.ReadToken()
				if err != nil {
					return nil, err
				}
				n.keys = append(n.keys, t.String())
			}
			c, err := parseNode(d)
			if err != nil {
				return nil, err
			}
			n.elems = append(n.elems, c)
		}
		_, err := d.ReadToken()
		return n, err
	case 0:
		_, err := d.ReadToken()
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	default:
		v, err := d.ReadValue()
		return &node{kind: k, raw: bytes.Clone(v)}, err
	}
}

func (n *node) get(key string) *node {
	for i, k := range n.keys {
		if k == key {
			return n.elems[i]
		}
	}
	return nil
}

// nullRef returns the $ref targets of n when n is an anyOf with a
// {"type":"null"} branch: a nullable reference, as package schema writes
// a pointer back into its own cycle.
func (n *node) nullRef() []string {
	branches := n.get("anyOf")
	if n.kind != '{' || branches == nil || branches.kind != '[' {
		return nil
	}
	null := false
	var refs []string
	for _, b := range branches.elems {
		if b.kind != '{' {
			continue
		}
		if t := b.get("type"); t != nil && string(t.raw) == `"null"` {
			null = true
		}
		if r := b.get("$ref"); r != nil {
			refs = append(refs, refTarget(r))
		}
	}
	if !null {
		return nil
	}
	return refs
}

// refTarget names the schema a $ref points into: "#" for the root, the
// definition's name for "#/$defs/Name/...", or "" for anything else.
func refTarget(r *node) string {
	if r.kind != '"' {
		return ""
	}
	b, _ := jsontext.AppendUnquote(nil, r.raw)
	ref := string(b)
	if ref == "#" {
		return "#"
	}
	for _, p := range [...]string{"#/$defs/", "#/definitions/"} {
		if rest, ok := strings.CutPrefix(ref, p); ok {
			name, _, _ := strings.Cut(rest, "/")
			name = strings.ReplaceAll(strings.ReplaceAll(name, "~1", "/"), "~0", "~")
			if name != "" && name != "#" {
				return name
			}
		}
	}
	return ""
}

// refGraph maps each schema that can be referenced (the root "#" and the
// root's definitions) to the schemas its subtree references.
type refGraph map[string][]string

func (g refGraph) collect(n *node, owner string, root bool) {
	for i, c := range n.elems {
		if root && n.kind == '{' && (n.keys[i] == "$defs" || n.keys[i] == "definitions") && c.kind == '{' {
			for j, def := range c.elems {
				g.collect(def, c.keys[j], false)
			}
			continue
		}
		if n.kind == '{' && n.keys[i] == "$ref" {
			if t := refTarget(c); t != "" {
				g[owner] = append(g[owner], t)
			}
		}
		g.collect(c, owner, false)
	}
}

// loops reports whether a reference to target can lead back to owner: the
// ref is part of a cycle.
func (g refGraph) loops(target, owner string) bool {
	seen := map[string]bool{}
	stack := []string{target}
	for len(stack) > 0 {
		t := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if t == owner {
			return true
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		stack = append(stack, g[t]...)
	}
	return false
}

// relax drops required names whose property is a nullable reference in a
// cycle, everywhere in the schema, and reports whether anything changed.
// Other nullable properties stay required.
func (n *node) relax() bool {
	g := refGraph{}
	g.collect(n, "#", true)
	return n.relaxIn(g, "#", true)
}

func (n *node) relaxIn(g refGraph, owner string, root bool) bool {
	changed := false
	for i, c := range n.elems {
		if root && n.kind == '{' && (n.keys[i] == "$defs" || n.keys[i] == "definitions") && c.kind == '{' {
			for j, def := range c.elems {
				if def.relaxIn(g, c.keys[j], false) {
					changed = true
				}
			}
			continue
		}
		if c.relaxIn(g, owner, false) {
			changed = true
		}
	}
	if n.kind != '{' {
		return changed
	}
	req, props := n.get("required"), n.get("properties")
	if req == nil || props == nil || req.kind != '[' || props.kind != '{' {
		return changed
	}
	// Properties looked up by name, not a linear get per required name: a
	// schema with many properties must not cost the square of their count.
	// The first member of a repeated name wins, as get did.
	byName := make(map[string]*node, len(props.keys))
	for i, k := range props.keys {
		if _, ok := byName[k]; !ok {
			byName[k] = props.elems[i]
		}
	}
	kept := req.elems[:0]
	for _, r := range req.elems {
		if r.kind == '"' {
			b, _ := jsontext.AppendUnquote(nil, r.raw)
			if p := byName[string(b)]; p != nil && g.cyclic(p.nullRef(), owner) {
				changed = true
				continue
			}
		}
		kept = append(kept, r)
	}
	req.elems = kept
	return changed
}

func (g refGraph) cyclic(targets []string, owner string) bool {
	for _, t := range targets {
		if t != "" && g.loops(t, owner) {
			return true
		}
	}
	return false
}

func (n *node) write(e *jsonw.Enc) {
	switch n.kind {
	case '{':
		o := e.Object(nil)
		for i, k := range n.keys {
			o.Key(k)
			n.elems[i].write(e)
		}
		o.End()
	case '[':
		e.List(len(n.elems), func(i int) { n.elems[i].write(e) })
	default:
		e.Raw(n.raw)
	}
}
