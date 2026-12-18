package generatecontent

import (
	"bytes"
	"encoding/json/jsontext"
	"io"

	"charm.land/fantasy/v2/internal/jsonw"
)

// Gemini accepts JSON Schema in parametersJsonSchema and
// responseJsonSchema, $defs, $ref and additionalProperties included, but
// rejects a $ref cycle through required properties ("ref loops are only
// supported if they include optional or nullable property values"), even
// when the property also allows null, which is how package schema
// writes a required self-pointer. sanitize makes such properties
// optional: a nil pointer is omitted instead of sent as null, and the Go
// decoder treats both the same.
func sanitize(s jsontext.Value) jsontext.Value {
	if !bytes.Contains(s, []byte(`"$ref"`)) || !bytes.Contains(s, []byte(`"null"`)) {
		return s // the common case costs two scans
	}
	d := jsontext.NewDecoder(bytes.NewReader(s))
	n, err := parseNode(d)
	if err == nil && d.PeekKind() != 0 {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		_, err = d.ReadToken()
		if err == io.EOF {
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

// nullable reports whether n is an anyOf with a {"type":"null"} branch.
func (n *node) nullable() bool {
	any := n.get("anyOf")
	if n.kind != '{' || any == nil || any.kind != '[' {
		return false
	}
	for _, b := range any.elems {
		if t := b.get("type"); b.kind == '{' && t != nil && string(t.raw) == `"null"` {
			return true
		}
	}
	return false
}

// relax drops required names whose property is nullable, everywhere in
// n, and reports whether anything changed.
func (n *node) relax() bool {
	changed := false
	for _, c := range n.elems {
		if c.relax() {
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
	kept := req.elems[:0]
	for _, r := range req.elems {
		var name string
		if r.kind == '"' {
			b, _ := jsontext.AppendUnquote(nil, r.raw)
			name = string(b)
		}
		if p := props.get(name); p != nil && p.nullable() {
			changed = true
			continue
		}
		kept = append(kept, r)
	}
	req.elems = kept
	return changed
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
